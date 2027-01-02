// Package services implements the core business logic for parsing and sending test reports.
package services

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"qualflare-cli/internal/adapters/artifacts"
	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/core/ports"
)

// ReportService handles test report processing
type ReportService struct {
	parserFactory ports.ParserFactory
	sender        ports.ReportSender
	config        ports.ConfigProvider
	// warn receives operator-facing diagnostics only — never report data — so it is
	// stderr in production (stdout stays machine-parseable, BUG-03/04) and a buffer
	// under test.
	warn io.Writer
}

// NewReportService creates a new report service
func NewReportService(
	parserFactory ports.ParserFactory,
	sender ports.ReportSender,
	config ports.ConfigProvider,
) *ReportService {
	return &ReportService{
		parserFactory: parserFactory,
		sender:        sender,
		config:        config,
		warn:          os.Stderr,
	}
}

// warnWriter never returns nil, so a zero-value ReportService cannot panic on a warning.
func (s *ReportService) warnWriter() io.Writer {
	if s.warn == nil {
		return io.Discard
	}
	return s.warn
}

// ProcessTestResults parses files and sends results to the API. Once parsing
// succeeded, the returned summary carries the counts on every path, a failed
// send included, so a caller that absorbs the failure can still report them.
func (s *ReportService) ProcessTestResults(ctx context.Context, files []string, framework domain.Framework) (ports.UploadSummary, error) {
	report, err := s.ParseTestResults(ctx, files, framework)
	if err != nil {
		return ports.UploadSummary{}, err
	}
	summary := summarize(report)

	// Before the dry-run return too: a dry run says what a real run would do.
	if summary.Total == 0 && !s.config.AllowEmpty() {
		return summary, ports.NoTestsError(len(files))
	}

	// Before the dry-run return, so --dry-run shows what would be attached.
	if err := artifacts.AttachIfRequested(report, s.config.GetArtifactsDir(), s.warnWriter()); err != nil {
		return summary, err
	}

	// Check for dry run mode
	if s.config.IsDryRun() {
		return summary, nil
	}

	// context.Background(), not ctx: ctx here is runCollect's
	// context.WithTimeout(ctx, opts.timeout) (default 30s, the --timeout flag
	// meant for lightweight metadata requests), and context.WithTimeout always
	// resolves to the EARLIER of a parent and child deadline. Passing that ctx
	// through would silently cap UploadVideo's own, deliberately independent
	// 5-minute upload budget (see client.go's UploadVideo) at whatever was left
	// of the 30s after parsing and any earlier upload — for any real-sized
	// video, that composed deadline is routinely already exhausted, and since
	// video upload is fail-open, the failure is silent (a warning, but collect
	// still exits 0). Using context.Background() here lets UploadVideo's own
	// internal timeout be the only deadline governing upload duration.
	s.uploadFiles(context.Background(), report)
	// After the offload, so only what genuinely could not leave the body (non-image
	// types, and images whose upload failed) is at risk of being dropped.
	if err := s.enforceBodyLimit(report); err != nil {
		return summary, err
	}

	launch, err := s.sender.SendReport(ctx, report)
	if err != nil {
		return summary, err
	}
	summary.Launch, summary.URL = launch.Seq, launch.URL
	return summary, nil
}

// summarize sums the test counts over every suite of the report, with no
// launch number yet.
func summarize(report *domain.Launch) ports.UploadSummary {
	var sum ports.UploadSummary
	for i := range report.Suites {
		suite := &report.Suites[i]
		sum.Total += suite.TotalTests
		sum.Passed += suite.Passed
		sum.Failed += suite.Failed
		sum.Skipped += suite.Skipped
		sum.Errors += suite.Errors
	}
	return sum
}

// uploadFiles runs a run's two upload steps, artifacts then inline
// screenshots, with one refusal shared between them.
//
// Shared, because what one step learns holds for the other. A frozen workspace
// refuses every slot, so once the artifact step is refused the offload would
// earn the same answer for every screenshot. A full storage refuses by size, and
// a size refused in one step is as refused in the other. And the storage-full
// line is printed here, once, after both steps, with the total over both; each
// step printing its own would tell the user the same thing twice with two
// partial counts.
func (s *ReportService) uploadFiles(ctx context.Context, launch *domain.Launch) {
	refusal := &uploadRefusal{}
	s.resolveArtifacts(ctx, launch, refusal)
	s.offloadInline(ctx, launch, refusal)
	s.warnStorageFull(refusal)
}

// uploadRefusal is one run's record of the upload slots the server refused
// because the workspace is frozen or its storage is full, and of what that
// means for the files not yet asked.
//
// WHAT A REFUSAL SAYS ABOUT THE NEXT FILE. A freeze is about the workspace: it
// refuses every slot whatever the file, so after one, no slot is asked for the
// rest of the run. A full storage is about the workspace AND the file's size:
// the server refuses a slot when what is stored plus this file's size would
// pass the limit, so a refusal for a file of S bytes says that files of S bytes
// or more no longer fit, while a smaller one may. Each slot the server grants
// adds to the stored total, and nothing in a run takes from it, so the total
// only grows during a run and a refused size stays refused. That is what makes
// the smallest refused size a safe threshold: a file at least that large is not
// asked, a smaller one is. Asking again for every file instead would spend a
// round-trip per file to hear the same refusal, as v0.4.0's per-file lines did.
//
// The threshold is read before each slot request and lowered when a refusal
// comes back. A request already in flight when it moves still finishes: if it
// succeeded, its upload is used; if it was refused too, it is treated like the
// files never asked. The run's first refusal decides what is printed and what a
// refused file becomes (storage full or frozen).
//
// The eight concurrent offload uploads share it, hence the mutex. It lives for
// one run only: ReportService instances are reused across ProcessTestResults
// calls, and an earlier run's refusal must not stop a later run from asking.
type uploadRefusal struct {
	mu    sync.Mutex
	first ports.CodedError
	// frozen is set by a freeze refusal at any point in the run, first or not.
	frozen bool
	// threshold is the smallest size a storage refusal came back for, valid
	// when hasThreshold. A storage refusal for a file whose size could not be
	// read does not move it.
	threshold    int64
	hasThreshold bool
	// notUploaded counts the attachments, over both steps, that were refused or
	// never asked because of a storage refusal. Only the storage-full line reads it.
	notUploaded int
}

// unknownSize is the size of a file whose size could not be read. Such a file
// is asked, as before any refusal, and a refusal for it moves no threshold.
const unknownSize = -1

// asRefusal returns err as one of the two refusals, or false for any other
// error: a network fault or a server too old to accept the upload is not a
// refusal and keeps today's per-file handling. Detected by code through
// ports.CodedError, never by matching the message, which is the server's prose
// and free to change.
func asRefusal(err error) (ports.CodedError, bool) {
	var coded ports.CodedError
	if !errors.As(err, &coded) {
		return nil, false
	}
	switch coded.ErrorCode() {
	case ports.CodeStorageExceeded, ports.CodeWorkspaceFrozen:
		return coded, true
	}
	return nil, false
}

// observe reports whether err is one of the two refusals, and records it: as
// the run's refusal if it is the first, as a freeze, or as the size (when
// known) storage no longer has room for.
func (r *uploadRefusal) observe(err error, size int64) bool {
	coded, ok := asRefusal(err)
	if !ok {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.first == nil {
		r.first = coded
	}
	switch {
	case coded.ErrorCode() == ports.CodeWorkspaceFrozen:
		r.frozen = true
	case size != unknownSize && (!r.hasThreshold || size < r.threshold):
		r.threshold, r.hasThreshold = size, true
	}
	return true
}

// mayAsk reports whether a slot may be asked for a file of this size: not
// after a freeze, and not for a size storage has already refused.
func (r *uploadRefusal) mayAsk(size int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.frozen {
		return false
	}
	return !r.hasThreshold || size == unknownSize || size < r.threshold
}

// sizeMatters reports whether a file's size can decide whether it is asked,
// which is only once storage has refused one. Until then nothing is read from
// disk to find out.
func (r *uploadRefusal) sizeMatters() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hasThreshold && !r.frozen
}

// storageFull reports whether the run's first refusal is a full storage, the
// one refusal under which a file left behind is counted, and a screenshot left
// out.
func (r *uploadRefusal) storageFull() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.first != nil && r.first.ErrorCode() == ports.CodeStorageExceeded
}

func (r *uploadRefusal) countNotUploaded(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notUploaded += n
}

// warnStorageFull prints the run's one storage-full line, ending with the
// server's own message, which already says that results are saved and what the
// user can do about the files. The line does not promise the results are sent:
// it is printed before the send, which can still be refused for another reason.
//
// A frozen workspace prints nothing here: the send that follows is refused
// with the frozen 402, and that error carries the full reason. Saying it here
// as well would only print it twice.
func (s *ReportService) warnStorageFull(r *uploadRefusal) {
	r.mu.Lock()
	first, n := r.first, r.notUploaded
	r.mu.Unlock()
	if first == nil || first.ErrorCode() != ports.CodeStorageExceeded || n == 0 {
		return
	}
	fmt.Fprintf(s.warnWriter(), "warning: storage is full: %d file(s) were not uploaded. %s\n",
		n, first.ErrorMessage())
}

// localFileSize is the size a slot would be asked for a file on disk, or
// unknownSize when it cannot be read.
func localFileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return unknownSize
	}
	return info.Size()
}

// resolveArtifacts walks every attachment in the merged launch and resolves
// any LocalPath (set by the qualflare-native parser's ParsePath — see
// internal/adapters/parsers/native/qualflare) into a real StorageKey/FileSize
// via the presigned-URL flow.
//
// GATING. An artifact kind is only uploaded when --upload-artifacts asked for
// it; the default uploads nothing. A video or a Playwright trace is the largest
// thing in a report by an order of magnitude, and the previous behaviour
// uploaded every one automatically with no way to decline.
//
// A gated-out artifact is REMOVED from the payload, not merely left unresolved.
// That distinction is load-bearing: the server persists an attachment row from
// its Name alone — it does not filter out one with both Content and StorageKey
// empty — so leaving it would put an undownloadable placeholder in the UI for
// every skipped artifact. Dropping it means a gated run simply has no video
// rows, which is what the user asked for.
//
// A FAILED upload is deliberately not dropped, and keeps the old behaviour of
// leaving the placeholder: a fault is worth seeing in the UI, a deliberate skip
// is not.
//
// A REFUSED upload, when the workspace is frozen or its storage is full (see
// uploadRefusal), is told differently: no per-file `skipping` line, because the
// reason is the same for every file left out and repeating it per file buries it.
// The same goes for a file not asked because of an earlier refusal: after a
// freeze, every later one; after a storage refusal, every later one at least as
// large as the smallest refused size. Smaller files are still asked, in walk
// order, and may still fit.
//
// What a refused file becomes depends on the run's first refusal. Storage full:
// a video or trace keeps the failure's name-only placeholder, a screenshot on
// disk is left out of its case, as offloadInline leaves out an inline one (one
// kind of file, one outcome, however the reporter delivered it), and each is
// counted for the run's one storage-full line. Frozen: every refused artifact
// keeps the placeholder and nothing is said here, because the send that
// follows is refused with the full reason.
//
// Fail-open per attachment otherwise, matching the policy the reporters
// themselves used before this responsibility moved here.
//
// The ctx passed in by ProcessTestResults is deliberately NOT the
// deadline-bearing --timeout ctx — see the call site's comment — so a caller
// whose ctx is already expired or near-expired does not, by itself, prevent an
// upload from being attempted here.
func (s *ReportService) resolveArtifacts(ctx context.Context, launch *domain.Launch, refusal *uploadRefusal) {
	// Memoizes one upload's result per distinct absolute LocalPath, so an
	// artifact referenced by more than one attachment (e.g. a spec-level
	// recording attached to several test cases) is uploaded once, not once per
	// attachment. Scoped to a single call — ReportService instances are reused
	// across unrelated ProcessTestResults calls (in tests, at least) where a
	// stale entry would be wrong.
	type uploadResult struct {
		storageKey string
		fileSize   int64
		err        error
		// refused: the slot was refused, or never asked because of an earlier
		// refusal.
		refused bool
	}
	uploaded := make(map[string]uploadResult)
	skipped := make(map[string]int)

	for i := range launch.Suites {
		for j := range launch.Suites[i].Cases {
			attachments := launch.Suites[i].Cases[j].Attachments
			kept := attachments[:0]

			for k := range attachments {
				if attachments[k].LocalPath == "" && attachments[k].SkipReason == "" {
					kept = append(kept, attachments[k])
					continue
				}

				kind := attachments[k].ArtifactKind
				// A skipped file that would have travelled inline has no kind.
				// Without its content there is nothing to send.
				if kind == "" && attachments[k].SkipReason != "" {
					fmt.Fprintf(s.warnWriter(), "skipping attachment %q (%q): %s\n",
						attachments[k].Name, attachments[k].SkippedPath, attachments[k].SkipReason)
					continue
				}
				if !s.config.IsArtifactUploadEnabled(kind) {
					// Dropped, not kept — see the placeholder note above.
					skipped[kind]++
					continue
				}

				if reason := attachments[k].SkipReason; reason != "" {
					fmt.Fprintf(s.warnWriter(), "skipping %s attachment %q (%q): %s\n",
						kind, attachments[k].Name, attachments[k].SkippedPath, reason)
					attachments[k].SkippedPath = ""
					attachments[k].SkipReason = ""
					attachments[k].ArtifactKind = ""
					kept = append(kept, attachments[k])
					continue
				}

				localPath := attachments[k].LocalPath
				result, ok := uploaded[localPath]
				if !ok {
					// The size is read only once it can matter, so a run with
					// no refusal reads nothing more from disk than before.
					size := int64(unknownSize)
					if refusal.sizeMatters() {
						size = localFileSize(localPath)
					}
					if !refusal.mayAsk(size) {
						result = uploadResult{refused: true}
					} else {
						storageKey, fileSize, err := s.sender.UploadVideo(ctx, localPath, attachments[k].MimeType)
						if _, isRefusal := asRefusal(err); isRefusal && size == unknownSize {
							// Refused now, so its size is what sets the threshold.
							size = localFileSize(localPath)
						}
						result = uploadResult{storageKey: storageKey, fileSize: fileSize, err: err,
							refused: refusal.observe(err, size)}
					}
					uploaded[localPath] = result
				}

				if result.refused {
					// See the refusal note above. Counted per attachment, not
					// per file on disk: the count is of what the report will lack.
					if refusal.storageFull() {
						refusal.countNotUploaded(1)
						if kind == domain.ArtifactKindImage {
							continue
						}
					}
					attachments[k].LocalPath = ""
					attachments[k].ArtifactKind = ""
					kept = append(kept, attachments[k])
					continue
				}
				if result.err != nil {
					fmt.Fprintf(s.warnWriter(), "skipping %s attachment %q (%s): %v\n",
						kind, attachments[k].Name, localPath, result.err)
					attachments[k].LocalPath = ""
					attachments[k].ArtifactKind = ""
					kept = append(kept, attachments[k])
					continue
				}
				attachments[k].StorageKey = result.storageKey
				attachments[k].FileSize = result.fileSize
				attachments[k].LocalPath = ""
				attachments[k].ArtifactKind = ""
				kept = append(kept, attachments[k])
			}
			launch.Suites[i].Cases[j].Attachments = kept
		}
	}

	s.warnSkippedArtifacts(skipped)
}

// attachmentUploadConcurrency bounds how many attachment PUTs are in flight.
// Serial uploads would make a suite with hundreds of screenshots unusable at
// collect time; unbounded would open a socket per attachment.
const attachmentUploadConcurrency = 8

// offloadableExtensions is the MIME set the attachment-upload endpoint accepts
// for inline content, mapped to the extension its cross-check demands.
//
// Anything else — text/plain logs, text/markdown error context, application/json
// — stays inline exactly as before. Attempting those would spend a presign
// round-trip per attachment to earn a 400 and a warning, which is worse than the
// inlining it was meant to avoid.
//
// Video and zip are absent deliberately: those never arrive as inline content.
// They come in as LocalPath and are handled by resolveArtifacts, which runs
// first.
var offloadableExtensions = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
}

// offloadFilename builds the name sent to the presign call.
//
// It must not be the attachment's display name. Reporters name attachments for
// humans — Playwright's screenshots arrive as "screenshot", with no extension at
// all — while the server cross-checks the extension against the declared MIME
// type and rejects a mismatch. Deriving the name from the MIME is the only way
// the two can agree.
func offloadFilename(name, mimeType string) (string, bool) {
	ext, ok := offloadableExtensions[mimeType]
	if !ok {
		return "", false
	}
	base := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "attachment"
	}
	return base + ext, true
}

// offloadInline moves every base64 `content` attachment out of the request
// body and into blob storage, replacing it with a storageKey.
//
// WHY THIS EXISTS
// An inlined attachment competes with the test results for /collect's single
// 10MB body budget. Reporters guard that with a per-run inline cap, but the cap
// is PER PROCESS and collect merges every shard into ONE request, so it does not
// compose: eleven shards each honouring a 750KB budget still assemble a body
// over the limit, and the server answers with a 413 that loses the entire
// launch. Nobody has to raise a cap for this to happen.
//
// Videos and traces already avoid the body this way. This puts screenshots on
// the same path.
//
// Fail-open per attachment, matching resolveArtifacts: an upload that fails
// leaves the attachment inline and warns. Dropping a user's screenshot to save
// a request would be the wrong trade — worst case we are back to today's
// behaviour for that one file.
//
// A REFUSED upload is the exception, and the two refusals differ (see
// uploadRefusal for which later screenshots are then not asked). When storage
// is full, the server refused this very file, so sending it inline anyway would
// either be removed by the server (when the workspace is already over its
// limit, /collect strips every inline file and says so) or slip past the limit
// the server just enforced. A refused screenshot is therefore left out of its
// case, as dropDeclinedInlineImages leaves out a declined one, and counted for
// the run's one storage-full line instead of the per-file "left inline"
// warning. When the workspace is frozen the send itself is refused, with the
// reason, so the screenshots are left exactly as they were and nothing is said
// here.
func (s *ReportService) offloadInline(ctx context.Context, launch *domain.Launch, refusal *uploadRefusal) {
	// Declining images has to decline the inline ones too. A reporter older
	// than the localImagePath contract still base64-inlines its screenshots, so
	// gating only the LocalPath path would leave --upload-artifacts=none
	// delivering exactly the images it was asked not to -- and delivering them
	// the expensive way, inside the /collect body.
	if !s.config.IsArtifactUploadEnabled(domain.ArtifactKindImage) {
		s.dropDeclinedInlineImages(launch)
		return
	}

	type target struct {
		suite, kase, att int
		data             []byte
		filename         string
	}

	var targets []target
	for i := range launch.Suites {
		for j := range launch.Suites[i].Cases {
			atts := launch.Suites[i].Cases[j].Attachments
			for k := range atts {
				if atts[k].Content == "" || atts[k].StorageKey != "" {
					continue
				}
				filename, ok := offloadFilename(atts[k].Name, atts[k].MimeType)
				if !ok {
					// Not a type this endpoint accepts; leave it inline.
					continue
				}
				data, err := base64.StdEncoding.DecodeString(atts[k].Content)
				if err != nil {
					// Not ours to report: the parser accepted this content, and a
					// decode failure here would be a confusing place to surface it.
					continue
				}
				targets = append(targets, target{i, j, k, data, filename})
			}
		}
	}
	if len(targets) == 0 {
		return
	}

	// One upload per distinct payload. The same screenshot attached to several
	// cases is one object in storage, mirroring how resolveArtifacts
	// memoises by path.
	type uploaded struct {
		storageKey string
		size       int64
		err        error
		// refused: the slot was refused, or never asked because of an earlier
		// refusal.
		refused bool
	}
	var mu sync.Mutex
	byHash := make(map[string]*uploaded)
	order := make([]string, 0, len(targets))
	hashes := make([]string, len(targets))
	for i, t := range targets {
		h := fmt.Sprintf("%x", sha256.Sum256(t.data))
		hashes[i] = h
		if _, seen := byHash[h]; !seen {
			byHash[h] = nil
			order = append(order, h)
		}
	}
	firstFor := make(map[string]target, len(order))
	for i, t := range targets {
		if _, ok := firstFor[hashes[i]]; !ok {
			firstFor[hashes[i]] = t
		}
	}
	// Smallest first, so a full storage costs at most one round of requests.
	// When the workspace is already over its limit, the uploads in flight are
	// then the smallest ones, the first refusal sets the threshold at or below
	// every size still waiting, and no slot is asked after the eight in flight.
	// Asked in list order instead, one large screenshot refused first would let
	// every smaller one after it be asked and refused in turn. Stable, so equal
	// sizes keep their order; the order does not change the launch that is sent,
	// since results are applied per attachment below.
	sort.SliceStable(order, func(a, b int) bool {
		return len(firstFor[order[a]].data) < len(firstFor[order[b]].data)
	})

	sem := make(chan struct{}, attachmentUploadConcurrency)
	var wg sync.WaitGroup
	for _, h := range order {
		h, t := h, firstFor[h]
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			// Read here, after taking a slot, not when the goroutine is
			// started: a refusal is recorded before the refused upload releases
			// its slot, so every upload started after it sees it. The size is
			// the decoded bytes, what the slot is asked for.
			size := int64(len(t.data))
			if !refusal.mayAsk(size) {
				mu.Lock()
				byHash[h] = &uploaded{refused: true}
				mu.Unlock()
				return
			}
			att := launch.Suites[t.suite].Cases[t.kase].Attachments[t.att]
			key, gotSize, err := s.sender.UploadAttachment(ctx, t.data, att.MimeType, t.filename)
			res := &uploaded{storageKey: key, size: gotSize, err: err, refused: refusal.observe(err, size)}
			mu.Lock()
			byHash[h] = res
			mu.Unlock()
		}()
	}
	wg.Wait()

	// Read once, after every upload has answered: by now the run's first
	// refusal, the one that decides, can no longer change.
	storageFull := refusal.storageFull()
	var drop []inlineCandidate
	failed := 0
	var firstErr error
	for i, t := range targets {
		res := byHash[hashes[i]]
		if res != nil && res.refused {
			// Frozen: left inline and untouched, see the refusal note above.
			// Storage full: removed, but only once every target is resolved,
			// so no removal shifts an index still to be read; removeAttachments
			// (body_limit.go) takes every position at once. Identical content
			// is one request, so every attachment sharing a refused payload
			// goes, and each counts.
			if storageFull {
				drop = append(drop, inlineCandidate{suite: t.suite, kase: t.kase, att: t.att})
			}
			continue
		}
		if res == nil || res.err != nil {
			failed++
			if firstErr == nil && res != nil {
				firstErr = res.err
			}
			continue
		}
		att := &launch.Suites[t.suite].Cases[t.kase].Attachments[t.att]
		att.StorageKey = res.storageKey
		att.FileSize = res.size
		att.Content = ""
	}
	if len(drop) > 0 {
		removeAttachments(launch, drop)
		refusal.countNotUploaded(len(drop))
	}
	// Counts only the uploads that failed for another reason: a refusal has its
	// own line (or, frozen, none), so a run where every failure is the refusal
	// does not print this.
	if failed > 0 {
		// The cause, not just the count. "could not be uploaded" alone sends the
		// reader to the server logs for something the client already knows — and
		// the likeliest cause is a server too old to accept image uploads, which
		// this makes obvious rather than mysterious.
		reason := "unknown error"
		if firstErr != nil {
			reason = firstErr.Error()
		}
		fmt.Fprintf(s.warnWriter(),
			"%d attachment(s) could not be uploaded and were left inline; they still count against the "+
				"request size. First failure: %s\n",
			failed, reason)
	}
}

// warnSkippedArtifacts tells the user exactly what was left out and how to
// include it. Silence here would be the worst outcome of the gate: videos used
// to upload automatically, so someone upgrading loses them, and must be told
// why rather than discovering it in the UI.
func (s *ReportService) warnSkippedArtifacts(skipped map[string]int) {
	if len(skipped) == 0 {
		return
	}
	kinds := make([]string, 0, len(skipped))
	for _, kind := range domain.AllArtifactKinds() {
		if skipped[kind] > 0 {
			kinds = append(kinds, fmt.Sprintf("%d %s", skipped[kind], kind))
		}
	}
	fmt.Fprintf(s.warnWriter(),
		"skipped %s attachment(s): upload them with --upload-artifacts=%s\n",
		strings.Join(kinds, ", "), strings.Join(sortedKeys(skipped), ","))
}

// sortedKeys keeps the suggested flag value deterministic, so the message is
// the same across runs and copy-pasteable from any of them.
func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ParseTestResults parses files and returns the parsed report without sending
func (s *ReportService) ParseTestResults(ctx context.Context, files []string, framework domain.Framework) (*domain.Launch, error) {
	if len(files) == 0 {
		return nil, errors.New("no files provided")
	}

	// Dedupe by resolved absolute path: the same file passed twice (directly or
	// via overlapping globs) was parsed twice and silently double-counted every
	// result in it (BUG-40).
	files = dedupeFiles(files)

	var parser ports.Parser
	var err error

	// Get parser for specified framework
	if framework != "" {
		parser, err = s.parserFactory.GetParser(framework)
		if err != nil {
			return nil, fmt.Errorf("failed to get parser for framework %s: %w", framework, err)
		}
	}

	testSuites := make([]domain.Suite, 0, len(files))
	detected := make(map[domain.Framework]struct{})

	for _, filePath := range files {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		currentParser := parser

		// Auto-detect the framework when --format was not given.
		if currentParser == nil {
			p, detectedFramework, perr := s.parserForFile(filePath)
			if perr != nil {
				return nil, perr
			}
			currentParser = p
			detected[detectedFramework] = struct{}{}
		}

		suite, parseErr := s.parseFile(filePath, currentParser)
		if parseErr != nil {
			// A bad file whatever parseErr wraps: a cut-off JSON report fails
			// with io.ErrUnexpectedEOF, an unreadable one with an errno.
			return nil, &ports.ParseError{Path: filePath, Err: parseErr}
		}

		// The rest of --no-capture-output is applied in createReport, which sees only
		// []domain.Suite. This half has to happen here because it is the one filter
		// that depends on WHICH parser produced the suite, and that is known only
		// inside this loop — a launch can mix frameworks, so the launch-level label
		// resolved below cannot answer it.
		if s.config.IsNoCaptureOutput() {
			stripUserAuthoredSuiteProperties(suite, currentParser.GetFramework())
		}

		testSuites = append(testSuites, *suite)
	}

	framework = resolveLaunchFramework(parser, detected, framework, testSuites)

	return s.createReport(testSuites, framework), nil
}

// parserForFile detects a file's framework and returns the parser for it, reporting
// which framework was detected so the caller can track agreement across files.
func (s *ReportService) parserForFile(filePath string) (ports.Parser, domain.Framework, error) {
	detectedFramework, err := s.detectFramework(filePath)
	if err != nil {
		return nil, "", fmt.Errorf("failed to detect framework for file %s: %w", filePath, err)
	}

	parser, err := s.parserFactory.GetParser(detectedFramework)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get parser for detected framework %s: %w", detectedFramework, err)
	}
	return parser, detectedFramework, nil
}

// resolveLaunchFramework picks the label for the launch as a whole. An explicit --format
// wins. Otherwise, when every auto-detected file agreed, that framework is used; when
// they disagree the launch is labelled "mixed" rather than tagged with whichever file
// happened to be parsed first (BUG-41). The server stores framework as a free string
// (required,max=100), so "mixed" is a valid, honest label.
//
// # Passthrough formats never label the launch
//
// qualflare-json and ctrf are how a report TRAVELLED, not what produced it. Taking
// parser.GetFramework() for them labelled every plugin upload "qualflare-json" and every
// third-party upload "ctrf" — measured on production 2026-09-06, 81 launches across six
// @qualflare-* projects, all of them.
//
// Both formats carry the real producer and both parsers already read it (qualflare-json
// from its top-level `framework`, CTRF from `results.tool.name`) to pick each suite's
// category. They now also record it as PropSourceFramework, which is what this reads.
//
// Resolution mirrors the auto-detect arm exactly, because it is the same question asked
// of one file's contents rather than of several files: one distinct producer wins, several
// are "mixed", none falls back to the format name — which is at least true, if unhelpful,
// and better than naming a producer we could not determine.
func resolveLaunchFramework(
	parser ports.Parser,
	detected map[domain.Framework]struct{},
	current domain.Framework,
	suites []domain.Suite,
) domain.Framework {
	switch {
	case parser != nil:
		return unwrapPassthrough(parser.GetFramework(), suites)
	case len(detected) > 1:
		return "mixed"
	case len(detected) == 1:
		for f := range detected {
			// Auto-detect resolves a report directory to qualflare-json, which is how
			// every reporter's documented `collect ./qualflare-results` arrives. The
			// unwrap belongs here too, or the commonest path keeps the format's name.
			return unwrapPassthrough(f, suites)
		}
	}
	return current
}

// unwrapPassthrough replaces a transport format with the tool that produced the
// results, when the suites agree on one.
func unwrapPassthrough(f domain.Framework, suites []domain.Suite) domain.Framework {
	if !isPassthroughFormat(f) {
		return f
	}
	switch produced := producersOf(suites); len(produced) {
	case 1:
		return produced[0]
	case 0:
		return f
	default:
		return "mixed"
	}
}

// isPassthroughFormat reports whether a framework value names a TRANSPORT rather
// than a producing tool.
func isPassthroughFormat(f domain.Framework) bool {
	return f == domain.FrameworkQualflareJSON || f == domain.FrameworkCTRF || f == domain.FrameworkAllure
}

// producersOf returns the distinct producing frameworks the suites recorded, in a
// stable order so a two-producer launch cannot flip between runs.
func producersOf(suites []domain.Suite) []domain.Framework {
	seen := map[string]struct{}{}
	var out []domain.Framework
	for _, s := range suites {
		v := s.Properties[domain.PropSourceFramework]
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, domain.Framework(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ValidateFiles validates that files can be parsed
func (s *ReportService) ValidateFiles(ctx context.Context, files []string, framework domain.Framework) ([]ports.ValidationResult, error) {
	results := make([]ports.ValidationResult, 0, len(files))

	for _, filePath := range files {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		result := ports.ValidationResult{
			FilePath: filePath,
		}

		// Check if file exists
		if _, err := os.Stat(filePath); os.IsNotExist(err) {
			result.Valid = false
			result.Error = "file does not exist"
			results = append(results, result)
			continue
		}

		// Detect or use specified framework
		var detectedFramework domain.Framework
		var err error

		if framework != "" {
			detectedFramework = framework
		} else {
			detectedFramework, err = s.detectFramework(filePath)
			if err != nil {
				result.Valid = false
				result.Error = fmt.Sprintf("failed to detect framework: %v", err)
				results = append(results, result)
				continue
			}
		}

		result.Framework = detectedFramework

		// Get parser
		parser, err := s.parserFactory.GetParser(detectedFramework)
		if err != nil {
			result.Valid = false
			result.Error = fmt.Sprintf("unsupported framework: %s", detectedFramework)
			results = append(results, result)
			continue
		}

		// Try to parse the file
		suite, err := s.parseFile(filePath, parser)
		if err != nil {
			result.Valid = false
			result.Error = fmt.Sprintf("parse error: %v", err)
			results = append(results, result)
			continue
		}

		result.Valid = true
		result.TestCount = suite.TotalTests
		results = append(results, result)
	}

	return results, nil
}

// detectFramework detects the framework for a file
func (s *ReportService) detectFramework(filePath string) (domain.Framework, error) {
	// Check file size before reading
	info, err := os.Stat(filePath)
	if err != nil {
		return s.parserFactory.DetectFramework(filePath)
	}
	if info.Size() > s.config.GetMaxFileSize() {
		return "", fmt.Errorf("file %s is too large (%d bytes, max %d bytes)", filePath, info.Size(), s.config.GetMaxFileSize())
	}

	// First try content-based detection
	content, err := os.ReadFile(filePath)
	if err != nil {
		// Fall back to filename-based detection
		return s.parserFactory.DetectFramework(filePath)
	}

	return s.parserFactory.DetectFrameworkFromContent(filePath, content)
}

// parseFile parses a single file using the specified parser
func (s *ReportService) parseFile(filePath string, parser ports.Parser) (*domain.Suite, error) {
	// Enforce the size cap here (not only in detectFramework): passing --format
	// skips detection entirely, so without this an unbounded file is read
	// straight into memory (BUG-18). Skipped for a directory (e.g. an XCTest
	// .xcresult bundle) — a directory-entry's Stat size isn't what this cap
	// protects against, and a PathAwareParser reading one owns its own I/O
	// bounds.
	if info, statErr := os.Stat(filePath); statErr == nil && !info.IsDir() && info.Size() > s.config.GetMaxFileSize() {
		return nil, fmt.Errorf("file %s is too large (%d bytes, max %d bytes)", filePath, info.Size(), s.config.GetMaxFileSize())
	}

	// Opt-in extension point: a parser needing directory-bundle access
	// takes over all I/O for this input.
	if pathParser, ok := parser.(ports.PathAwareParser); ok {
		suite, err := pathParser.ParsePath(filePath)
		if err != nil {
			return nil, fmt.Errorf("failed to parse file content: %w", err)
		}
		return suite, nil
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer func() { _ = file.Close() }()

	suite, err := parser.Parse(file)
	if err != nil {
		return nil, fmt.Errorf("failed to parse file content: %w", err)
	}

	return suite, nil
}

// dedupeFiles removes duplicate file arguments, keying on the resolved absolute
// path (so ./r.xml and r.xml collapse) while preserving order and the original
// path strings. Paths that fail to resolve fall back to their literal value.
func dedupeFiles(files []string) []string {
	seen := make(map[string]struct{}, len(files))
	out := make([]string, 0, len(files))
	for _, f := range files {
		key := f
		if abs, err := filepath.Abs(f); err == nil {
			key = abs
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	return out
}

// createReport creates a Launch report from test suites
func (s *ReportService) createReport(testSuites []domain.Suite, framework domain.Framework) *domain.Launch {
	normalizeCasePriorities(testSuites)
	if s.config.IsNoCaptureOutput() {
		// Suite-level properties are filtered in ParseTestResults, where the producing
		// parser is still known — see stripUserAuthoredSuiteProperties.
		stripSensitiveCaseProperties(testSuites)
	}
	if s.config.IsShard() {
		tagShardsByFile(testSuites, s.warnWriter())
	}

	// browser/platform are already structural, parser-generated Suite.Properties
	// (Selenium, Playwright, TestCafe) — promoting them here is not putting new
	// user-authored data through an unvetted path, so no --no-capture-output
	// allowlist consideration is needed for THIS producer specifically. A future
	// producer of user-authored Launch.Properties (e.g. a --property flag) would
	// need its own allowlist, same as stripUserAuthoredSuiteProperties's pytest case.
	launchProps := promoteConsistentSuiteProperties(testSuites, "browser", "platform", "environment",
		domain.PropCIProvider, domain.PropCIBuildNumber, domain.PropCIRunURL, domain.PropCIPRNumber)

	// The qualflare-json reporters write the environment they were configured
	// with into their report. Until this was read, it went nowhere and the
	// launch landed in the CLI's default environment instead — silently, and
	// wherever "development" existed, in the wrong place rather than nowhere.
	// A --environment flag or QF_ENVIRONMENT still wins: the person running
	// the upload outranks the file being uploaded.
	//
	// It is deleted from launchProps afterwards because Environment is a
	// first-class Launch field the server validates and displays; leaving a
	// duplicate "environment" property would just be noise in the UI.
	s.config.SetEnvironmentFallback(launchProps["environment"])
	delete(launchProps, "environment")

	// Same story as environment, one field over: the report knows it ran on ios,
	// and until this was read the launch claimed "api".
	if s.config.SetPlatformFallback(launchProps["platform"]) {
		// Promoted to a first-class field; a duplicate property would just be noise.
		// A DECLINED value stays a property — that is the only place it survives.
		delete(launchProps, "platform")
	}

	ci := takeCIMetadata(launchProps)
	if !namesCI(testSuites) || ci.runURL != "" {
		ci.fillFrom(s.config.GetCIRun())
	}
	// The CI keys are a carry channel, not suite data: unlike platform and
	// browser they describe the run as a whole, so leaving copies on every suite
	// would show the same build number on each one.
	for _, suite := range testSuites {
		for _, k := range []string{domain.PropCIProvider, domain.PropCIBuildNumber, domain.PropCIRunURL, domain.PropCIPRNumber} {
			delete(suite.Properties, k)
		}
	}

	return &domain.Launch{
		Framework:     string(framework),
		Platform:      s.config.GetPlatform(),
		OS:            fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		Browser:       launchProps["browser"],
		Environment:   s.config.GetEnvironment(),
		Language:      s.config.GetLanguage(),
		Milestone:     s.config.GetMilestone(),
		Branch:        s.config.GetBranch(),
		Commit:        s.config.GetCommit(),
		CommitMessage: s.config.GetCommitMessage(),

		CIProvider:    ci.provider,
		CIBuildNumber: ci.buildNumber,
		CIRunURL:      ci.runURL,
		CIPRNumber:    ci.prNumber,
		CIJob:         ci.job,
		Metadata: domain.Metadata{
			Version:   s.config.GetCLIVersion(),
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			CLIName:   "qf",
		},
		Properties: launchProps,
		Suites:     testSuites,
	}
}

// ciMetadata is the launch-level CI attribution a report carried.
type ciMetadata struct {
	provider    string
	buildNumber string
	runURL      string
	prNumber    *int32
	job         string
}

// namesCI reports whether a file of the upload brought CI details of its own. Files that
// disagree promote none, and the run they are uploaded from is not the answer to that.
func namesCI(suites []domain.Suite) bool {
	for _, suite := range suites {
		for _, k := range []string{domain.PropCIProvider, domain.PropCIBuildNumber, domain.PropCIRunURL, domain.PropCIPRNumber} {
			if suite.Properties[k] != "" {
				return true
			}
		}
	}
	return false
}

// attemptSuffix ends the address of one attempt of a GitHub Actions run.
var attemptSuffix = regexp.MustCompile(`/attempts/[0-9]+$`)

// fillFrom adds the run this command runs in, unless the report names another run. A report
// that already names an attempt keeps it: tests that ran once can be uploaded again.
func (ci *ciMetadata) fillFrom(run domain.CIRun) {
	if run.URL == "" || (ci.runURL != "" && attemptSuffix.ReplaceAllString(ci.runURL, "") != run.URL) {
		return
	}
	if ci.runURL == "" || ci.runURL == run.URL {
		ci.runURL = run.URL
		if run.Attempt != "" {
			ci.runURL += "/attempts/" + run.Attempt
		}
	}
	if ci.prNumber == nil && run.PRNumber > 0 {
		ci.prNumber = &run.PRNumber
	}
	ci.job = run.Job
}

// takeCIMetadata lifts the CI properties a passthrough parser recorded out of the
// promoted launch properties and onto first-class Launch fields, deleting them so
// the UI does not show the same value twice.
//
// Anything the API would reject is dropped rather than sent: its validation is
// per-launch, so one over-long build number would 422 the entire upload. A run
// URL must parse as absolute for the same reason -- `validate:"url"` is stricter
// than "non-empty string".
func takeCIMetadata(props map[string]string) ciMetadata {
	var ci ciMetadata
	take := func(key string, max int) string {
		v := props[key]
		delete(props, key)
		if v == "" || len(v) > max {
			return ""
		}
		return v
	}
	ci.provider = take(domain.PropCIProvider, 64)
	ci.buildNumber = take(domain.PropCIBuildNumber, 128)
	if raw := take(domain.PropCIRunURL, 2048); raw != "" {
		if u, err := url.Parse(raw); err == nil && u.IsAbs() && u.Host != "" {
			ci.runURL = raw
		}
	}
	if raw := take(domain.PropCIPRNumber, 32); raw != "" {
		// ParseInt with bitSize 32 does the range check itself, which is both the
		// honest way to say it and what keeps gosec's G109 quiet.
		if n, err := strconv.ParseInt(raw, 10, 32); err == nil && n >= 1 {
			v := int32(n)
			ci.prNumber = &v
		}
	}
	return ci
}

// promoteConsistentSuiteProperties collects, for each key, the value every
// suite that sets it agrees on. A key is omitted from the result — never
// guessed — when suites disagree (a genuine multi-browser/multi-platform
// run) or when no suite sets it at all. Suite-level values are left
// untouched; this only reads them.
func promoteConsistentSuiteProperties(suites []domain.Suite, keys ...string) map[string]string {
	result := make(map[string]string, len(keys))
	for _, key := range keys {
		value, consistent := "", true
		seen := false
		for _, suite := range suites {
			v, ok := suite.Properties[key]
			if !ok || v == "" {
				continue
			}
			if !seen {
				value, seen = v, true
				continue
			}
			if v != value {
				consistent = false
				break
			}
		}
		if seen && consistent {
			result[key] = value
		}
	}
	return result
}

// normalizeCasePriorities coerces every case's Priority into a value the API's
// `priority` enum accepts (critical/high/medium/low). Security parsers emit
// "info"/"unknown" severities, which an older server rejects with a 500 on the
// whole launch; this guarantees a valid wire payload regardless of API version.
// The server normalizes authoritatively too — this is defense in depth.
func normalizeCasePriorities(suites []domain.Suite) {
	for i := range suites {
		for j := range suites[i].Cases {
			suites[i].Cases[j].Priority = suites[i].Cases[j].Priority.ToCasePriority()
		}
	}
}

// structuralCaseProperties is the allowlist --no-capture-output keeps: every case
// property key this repo's own parsers synthesize from a report's structure. Their
// names AND values come from the tool's schema, never from free-form user text, so
// they cannot carry a secret the way captured output or a custom property can.
//
// Anything NOT listed here is treated as user-authored and dropped by
// stripSensitiveCaseProperties — see the comment there for why. Adding a parser that
// emits a new structural case property means adding its key here, or
// --no-capture-output users will silently lose it.
var structuralCaseProperties = map[string]struct{}{
	// Shared JUnit/pytest signals the parsers themselves interpret. The parsed values
	// already live in typed fields (ShardIndex, RetryCount) by the time this runs, so
	// keeping the raw properties is about not mangling a report the user can read back
	// — and each is a bounded integer written by tooling, not free-form text.
	"shard": {}, "retries": {}, "retryCount": {},

	// Source location (junit, pytest, jest, mocha, phpunit, rspec, cypress, playwright,
	// sonarqube, k6, testcafe).
	"file": {}, "line": {}, "line_number": {}, "path": {},

	// Test identity, grouping and environment (playwright, cypress, selenium, testcafe,
	// cucumber, karate, k6).
	"project": {}, "fullTitle": {}, "methodName": {}, "fixture": {}, "feature": {},
	"uri": {}, "group": {}, "speed": {}, "browser": {}, "userAgent": {},

	// newman request/response metadata.
	"method": {}, "responseCode": {}, "responseTime": {},

	// k6 check results.
	"passes": {}, "fails": {}, "passRate": {},

	// trivy / snyk package and vulnerability metadata (trivy's per-source cvss_<source>
	// keys are open-ended and handled by prefix in isStructuralProperty).
	"package": {}, "installedVersion": {}, "fixedVersion": {}, "version": {},
	"severity": {}, "url": {}, "resolution": {}, "cvssScore": {}, "isPatchable": {},
	"isUpgradable": {}, "language": {}, "packageManager": {}, "fixedIn": {},
	"dependencyPath": {},

	// zap alert metadata.
	"host": {}, "port": {}, "riskCode": {}, "riskDesc": {}, "confidence": {},
	"cweId": {}, "wascId": {}, "solution": {}, "reference": {}, "instanceCount": {},
	"affectedURL": {},

	// sonarqube issue metadata.
	"rule": {}, "ruleName": {}, "type": {}, "status": {}, "effort": {},
	"component": {}, "assignee": {},
}

// k6MetricAggregations are the aggregation keys k6 puts in a metric's `values` object,
// which the k6 parser copies verbatim onto each threshold case. They are tool-generated
// measurements, structural in exactly the way trivy's cvss_* scores are — but unlike
// cvss_*, several are bare English words that a test author could plausibly also use as
// a custom property name, so membership here is not sufficient on its own: see
// isStructuralProperty.
//
// Trend metrics also emit percentiles (p(90), p(95), and any p(N) a threshold defines),
// handled by prefix.
var k6MetricAggregations = map[string]struct{}{
	"avg": {}, "min": {}, "med": {}, "max": {}, "count": {}, "rate": {}, "value": {},
}

// isStructuralProperty reports whether a property is one this repo's parsers generate
// from a report's structure, rather than something a test author wrote.
//
// It takes the value as well as the key because one family of keys (k6's metric
// aggregations) cannot be decided by name alone. Callers with no value to offer — or
// that want the stricter key-only answer — pass "".
func isStructuralProperty(key, value string) bool {
	if _, ok := structuralCaseProperties[key]; ok {
		return true
	}
	// trivy emits one CVSS score per scoring source (cvss_nvd, cvss_redhat, ...): an
	// open-ended key set, but every member is generated by the scanner.
	if strings.HasPrefix(key, "cvss_") {
		return true
	}
	// k6 threshold metrics. The key alone is too weak a signal — "max" or "rate" is a
	// name a test author might also pick — so the value must also be what the k6 parser
	// writes there: a formatted float and nothing else. That keeps k6's threshold
	// numbers, which the flag was gutting for no security benefit, without handing every
	// passthrough parser a way to smuggle a secret out under a six-word vocabulary.
	if _, ok := k6MetricAggregations[key]; ok {
		return isFormattedNumber(value)
	}
	return strings.HasPrefix(key, "p(") && isFormattedNumber(value)
}

// isFormattedNumber reports whether s is entirely a decimal number, i.e. carries no
// information beyond a measurement. Empty is not a number, so a caller passing "" gets
// false for the value-dependent families.
func isFormattedNumber(s string) bool {
	if s == "" {
		return false
	}
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// stripSensitiveCaseProperties drops every case property that a parser did not
// generate itself, in place, for --no-capture-output (SEC-04).
//
// It started life deleting only system-out/system-err, which was equivalent to
// emptying the map back when captured output was the only thing JUnit-family parsers
// put in it. Once generic <property> values began flowing through (they have to — the
// "shard" fallback reads one), that equivalence broke: a
// <property name="AWS_SECRET_ACCESS_KEY" value="..."/> written by a test survived the
// very flag that exists to keep such values off the server. So the rule is now an
// allowlist: captured output, custom <property> values, TestCafe fixture/test meta and
// any other user-authored key are dropped, and only what isStructuralProperty accepts
// survives.
//
// Status, timing, error messages and attachments are untouched — only Properties is
// filtered. Ranging over a map while deleting from it is defined behaviour in Go, and
// ranging a nil map is a no-op.
func stripSensitiveCaseProperties(suites []domain.Suite) {
	for i := range suites {
		for j := range suites[i].Cases {
			for key, value := range suites[i].Cases[j].Properties {
				if !isStructuralProperty(key, value) {
					delete(suites[i].Cases[j].Properties, key)
				}
			}
		}
	}
}

// stripUserAuthoredSuiteProperties applies the same allowlist to a suite's own
// Properties, for --no-capture-output (SEC-04), when the producing parser is one that
// puts user-authored text there.
//
// Only pytest does. record_testsuite_property() is the sibling of the record_property()
// the case-level filter already covers, and pytest.go copies every <testsuite>-level
// <property> through verbatim, so a secret recorded that way survived the flag entirely
// — the case-level fix alone left the flag's promise half true. Every other parser fills
// suite Properties from fixed structural keys of its own (zapVersion, artifactName,
// browser, k6's http_req_* summary, ...) with no user-authored text among them, and
// junitxml does not decode <testsuite>-level <properties> at all, so they are left
// alone: filtering them would need a second, suite-specific allowlist whose only effect
// would be to silently gut scanner and load-test summaries the day a key is missed.
//
// Skipping non-pytest frameworks is a deliberate scope limit, not an oversight. Should
// another parser ever pass user-authored suite properties through, add it here.
func stripUserAuthoredSuiteProperties(suite *domain.Suite, framework domain.Framework) {
	if framework != domain.FrameworkPython {
		return
	}
	// The key-only form of the allowlist: pytest is a passthrough parser, so nothing it
	// puts here is a k6-style measurement, and the value-dependent families would only
	// widen what a record_testsuite_property() call can smuggle past the flag.
	for key := range suite.Properties {
		if !isStructuralProperty(key, "") {
			delete(suite.Properties, key)
		}
	}
}

// tagShardsByFile is mechanism B. testSuites[i] is exactly the i-th input
// file's parsed Suite, in the same order ParseTestResults processed the
// (globbed, deduped) files — i.e. post-glob-expansion (matches expand in
// filepath.Glob's lexical order via expandGlobs, non-glob args pass through
// literally, both in original argument order) and post-dedupeFiles (the
// same path given twice, directly or via overlapping globs, collapses to
// ONE file and gets exactly one shard slot, not two).
//
// Every case in file i gets shard_index = i (0-based), UNCONDITIONALLY
// overwriting whatever mechanism A or C already set: --shard is an
// explicit, per-invocation user statement that these files are separate
// shards/machines, and it must win even over a file's own native worker
// index. This is exactly the scenario --shard exists for — merging
// multiple already-parallel shards' own report files — where a native
// per-file WorkerIndex is only locally unique within that one shard/machine
// and would otherwise collide once merged with another file's WorkerIndex
// values (e.g. two Playwright shard files each have their own worker 0).
//
// With fewer than 2 suites (i.e. a single input file, post-dedupe), --shard
// is a no-op: there is nothing to number relative to another shard, and
// blindly stamping shard_index = 0 would silently clobber a real per-worker
// index a file's own parser already set (native WorkerIndex, or the
// shard-property fallback). This matches the flag's documented behavior
// ("requires 2+ files. Does not apply to a single file."). That no-op is
// announced on warn rather than taken silently: the user explicitly asked for
// --shard semantics, and a glob that collapsed to one file (or two spellings
// of the same path) otherwise looks like it worked.
//
// i is a slice index over the input files, so shard_index is inherently within
// the server's 32-bit range here — unlike the property-driven fallbacks, which
// bound-check their parsed value (base.ParseShardIndex).
func tagShardsByFile(suites []domain.Suite, warn io.Writer) {
	if len(suites) < 2 {
		// Counted after glob expansion and de-duplication, which is where the count can
		// differ from the number of arguments the user typed.
		fmt.Fprintf(warn,
			"warning: --shard requires 2+ input files to have any effect; %d file(s) left after glob expansion and de-duplication, shard tagging skipped\n",
			len(suites))
		return
	}
	for i := range suites {
		for j := range suites[i].Cases {
			suites[i].Cases[j].ShardIndex = domain.IntPtr(i)
		}
	}
}

// dropDeclinedInlineImages removes inline image attachments when image uploads
// were declined.
//
// Removed rather than left inline, matching resolveArtifacts: the
// server persists an attachment row from its Name alone, so keeping one with
// its Content stripped would put an undownloadable placeholder in the UI for
// every screenshot the user asked not to upload.
//
// Only the types the upload endpoint accepts are treated as images. A
// text/plain log has no artifact kind, was never gateable, and is left exactly
// where it was.
func (s *ReportService) dropDeclinedInlineImages(launch *domain.Launch) {
	dropped := 0
	for i := range launch.Suites {
		for j := range launch.Suites[i].Cases {
			atts := launch.Suites[i].Cases[j].Attachments
			kept := atts[:0]
			for k := range atts {
				if atts[k].Content != "" && atts[k].StorageKey == "" {
					if _, isImage := offloadableExtensions[atts[k].MimeType]; isImage {
						dropped++
						continue
					}
				}
				kept = append(kept, atts[k])
			}
			launch.Suites[i].Cases[j].Attachments = kept
		}
	}
	if dropped > 0 {
		fmt.Fprintf(s.warnWriter(),
			"skipped %d inline image attachment(s): --upload-artifacts declined %q\n",
			dropped, domain.ArtifactKindImage)
	}
}
