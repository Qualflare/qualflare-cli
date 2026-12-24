package xctest

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"qualflare-cli/internal/adapters/parsers/base"
	"qualflare-cli/internal/adapters/parsers/shared/toolrun"
	"qualflare-cli/internal/core/domain"
)

// Everything xcresulttool exposes beyond the case list and its activities:
// per-attempt retry history, and attachments with their bytes.
//
// The retry history is in the test listing already, as Repetition nodes. The
// attachments need an export whose manifest is keyed by test — which is why this
// is a parser change and not an in-process reporter for iOS.
//
// A rule runs through this whole file: READ NOTHING THAT IS TRANSLATED.
// xcresulttool localizes its human-facing strings, which is not obvious until
// you see it — on a Turkish-locale machine the same bundle reports
// `"duration": "0,75s"` and names its repetitions "First Run" and "Retry 1".
// Only numeric and structural fields (durationInSeconds, nodeType,
// nodeIdentifier, result) are safe; anything else would work in CI and break
// on a developer's laptop.

// Attachments are inlined up to base.MaxInlineAttachmentBytes and
// base.MaxInlineTotalBytes and take the artifact route beyond them.

// manifestEntry mirrors one element of the manifest.json that
// `xcresulttool export attachments` writes beside the exported files.
type manifestEntry struct {
	TestIdentifier string               `json:"testIdentifier"`
	TestURL        string               `json:"testIdentifierURL"`
	Attachments    []manifestAttachment `json:"attachments"`
}

type manifestAttachment struct {
	ExportedFileName           string `json:"exportedFileName"`
	SuggestedHumanReadableName string `json:"suggestedHumanReadableName"`
	IsAssociatedWithFailure    bool   `json:"isAssociatedWithFailure"`
	RepetitionNumber           int    `json:"repetitionNumber"`
	DeviceName                 string `json:"deviceName"`
}

// attemptsFromTestNode returns one attempt per repetition of a test, or nil when
// it ran once — a single attempt says only what the case already says.
//
// The repetitions are the test's own children, or lie under each device,
// configuration or argument it ran with. Xcode retries each of those on its own,
// so they are lined up by position: attempt 2 is every second repetition, and it
// failed if any of them did.
func attemptsFromTestNode(test testNode) []domain.Attempt {
	var attempts []domain.Attempt
	var walk func(nodes []testNode)
	walk = func(nodes []testNode) {
		i := 0
		for _, n := range nodes {
			if n.NodeType != "Repetition" {
				walk(n.Children)
				continue
			}
			if i == len(attempts) {
				// Numbered by position, not by nodeIdentifier: the identifier is
				// a string whose meaning is xcresulttool's, and the wire wants a
				// 1-based sequence.
				attempts = append(attempts, domain.Attempt{Number: i + 1, Status: mapTestResult(n.Result)})
			}
			a := &attempts[i]
			if !didNotPass(a.Status) {
				a.Status = mapTestResult(n.Result)
			}
			a.Duration += time.Duration(n.DurationInSeconds * float64(time.Second))
			// Kept verbatim, including any "failed - " prefix: that is
			// xcresulttool's own wording and may itself be translated.
			if m := strings.Join(failureMessages(n.Children), "\n"); m != "" {
				a.Message = strings.TrimPrefix(a.Message+"\n"+m, "\n")
			}
			i++
		}
	}
	walk(test.Children)

	if len(attempts) < 2 {
		return nil
	}
	return attempts
}

// totalDuration is the time a test took in all. A retried test's own duration
// is the average of its attempts.
func totalDuration(c *domain.Case) time.Duration {
	if len(c.Attempts) == 0 {
		return c.Duration
	}
	var total time.Duration
	for _, a := range c.Attempts {
		total += a.Duration
	}
	return total
}

// retrySummary derives the two flags the wire carries alongside the attempts.
// Flaky means it ended green after being red — a test that failed every time
// is simply failed, however many attempts it took.
func retrySummary(attempts []domain.Attempt) (retries int, flaky bool) {
	if len(attempts) < 2 {
		return 0, false
	}
	retries = len(attempts) - 1
	last := attempts[len(attempts)-1]
	if last.Status != domain.StatusPassed {
		return retries, false
	}
	for _, a := range attempts[:len(attempts)-1] {
		if a.Status == domain.StatusFailed || a.Status == domain.StatusError {
			return retries, true
		}
	}
	return retries, false
}

// The server's limits. It refuses the whole launch, not the one test, over a
// test with more attachments or an attachment with a longer name.
const (
	maxCaseAttachments = 50
	maxAttachmentName  = 255
)

// capAttachments brings one test's attachments down to the server's limit and
// says how many it left out. First to go are the files nobody can open (Apple's
// own event and view-hierarchy records), then the last of the ordinary ones; the
// files recorded with a failure go last. What stays keeps its order.
func capAttachments(atts []exportedAttachment) (kept []domain.Attachment, dropped int) {
	excess := len(atts) - maxCaseAttachments
	drop := make(map[int]bool)
	for _, droppable := range []func(a exportedAttachment) bool{
		func(a exportedAttachment) bool { return !a.failure && a.MimeType == mimeUnknown },
		func(a exportedAttachment) bool { return !a.failure },
		func(exportedAttachment) bool { return true },
	} {
		for i := len(atts) - 1; i >= 0 && len(drop) < excess; i-- {
			if droppable(atts[i]) {
				drop[i] = true
			}
		}
	}
	for i, a := range atts {
		if !drop[i] {
			kept = append(kept, a.Attachment)
		}
	}
	return kept, len(drop)
}

// exportedAttachment keeps what capAttachments needs to choose.
type exportedAttachment struct {
	domain.Attachment
	failure bool // recorded with a failure
}

// exportAttachments runs the export once for the whole bundle and returns the
// attachments keyed by test identifier, and by test URL (see testRefs).
//
// Once per run, not once per test: the export writes every attachment and one
// manifest, so asking per test would re-export the lot each time.
//
// The temp directory is deliberately not cleaned up here. The files outlive
// the parse — report_service resolves LocalPath and uploads them well after
// this returns — so deleting them here would delete the attachments before
// they are sent. They are small, and the OS reaps its temp directory.
func exportAttachments(ctx context.Context, bundlePath string) (map[string][]exportedAttachment, error) {
	dir, err := os.MkdirTemp("", "qf-xcresult-attachments-")
	if err != nil {
		return nil, err
	}
	if _, err := toolrun.Run(ctx, "xcrun", "xcresulttool", "export", "attachments",
		"--path", bundlePath, "--output-path", dir); err != nil {
		return nil, err
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("reading the export manifest: %w", err)
	}
	return attachmentsFromManifest(manifest, dir)
}

// attachmentsFromManifest maps the manifest onto domain attachments, reading
// each exported file from dir.
//
// Three routes, chosen by what the thing is:
//
//   - An image takes the artifact route (LocalPath + ArtifactKindImage), which
//     report_service uploads. Images are the kind that uploads BY DEFAULT, and
//     a screenshot is the reason to read attachments at all.
//   - A screen recording takes it too, as a video, whatever its size: videos
//     are opt-in (--upload-artifacts=video), and a short one is no exception.
//   - Anything else small is inlined as base64. Calling it a trace would make
//     it opt-in, so a plain text attachment would silently vanish for everyone
//     who never passed --upload-artifacts. Past the size limits it becomes a
//     trace after all, because a large file has no business in a report body.
func attachmentsFromManifest(manifest []byte, dir string) (map[string][]exportedAttachment, error) {
	var entries []manifestEntry
	if err := decodeXCResultJSON(manifest, &entries); err != nil {
		return nil, fmt.Errorf("decoding the export manifest: %w", err)
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}

	byTest := make(map[string][]exportedAttachment, len(entries))
	var inlined int64
	for _, e := range entries {
		for _, a := range e.Attachments {
			if a.ExportedFileName == "" {
				continue
			}
			path := filepath.Join(absDir, a.ExportedFileName)
			info, err := os.Stat(path)
			if err != nil {
				// The manifest named a file the export did not write. Losing
				// one attachment is better than losing the run.
				continue
			}

			att := domain.Attachment{
				Name:     cleanAttachmentName(a.SuggestedHumanReadableName),
				MimeType: mimeTypeForFile(path),
			}
			if att.Name == "" {
				att.Name = a.ExportedFileName
			}
			if name := []rune(att.Name); len(name) > maxAttachmentName {
				att.Name = string(name[:maxAttachmentName])
			}

			switch {
			case strings.HasPrefix(att.MimeType, "image/"):
				att.LocalPath = path
				att.ArtifactKind = domain.ArtifactKindImage
			case strings.HasPrefix(att.MimeType, "video/"):
				att.LocalPath = path
				att.ArtifactKind = domain.ArtifactKindVideo
			case info.Size() <= base.MaxInlineAttachmentBytes && inlined+info.Size() <= base.MaxInlineTotalBytes:
				content, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				att.Content = base64.StdEncoding.EncodeToString(content)
				inlined += info.Size()
			default:
				att.LocalPath = path
				att.ArtifactKind = domain.ArtifactKindTrace
			}

			exported := exportedAttachment{att, a.IsAssociatedWithFailure}
			byTest[e.TestIdentifier] = append(byTest[e.TestIdentifier], exported)
			if e.TestURL != "" {
				byTest[e.TestURL] = append(byTest[e.TestURL], exported)
			}
		}
	}
	return byTest, nil
}

// mangledAttachmentName matches how XCTest names an attachment on disk:
// the name the test gave it, then an index, then a UUID.
var mangledAttachmentName = regexp.MustCompile(`^(.+)_\d+_[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}(\.[^.]+)?$`)

// cleanAttachmentName recovers the name the test actually used.
//
// XCTest stores `screenshot.png` as
// `screenshot_0_D7579D4F-66F9-4664-9204-EF82E212000F.png`, and a report full
// of UUIDs is materially worse to read. This is cosmetic only: anything that
// does not match the mangling is returned untouched, so a wrong guess can
// never lose the real name.
func cleanAttachmentName(name string) string {
	m := mangledAttachmentName.FindStringSubmatch(name)
	if m == nil {
		return name
	}
	return m[1] + m[2]
}

const mimeUnknown = "application/octet-stream"

// mimeTypeForFile maps the exported extension. Deliberately a small explicit
// table rather than mime.TypeByExtension, whose answers depend on the host's
// own mime database — the same bundle would classify differently on different
// machines, which is the locale bug in another costume.
func mimeTypeForFile(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".heic":
		return "image/heic"
	case ".mov":
		return "video/quicktime"
	case ".mp4":
		return "video/mp4"
	case ".txt", ".log":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".xml":
		return "application/xml"
	default:
		return mimeUnknown
	}
}
