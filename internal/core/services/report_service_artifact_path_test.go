package services

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qualflare-cli/internal/adapters/parsers/native/qualflare"
	"qualflare-cli/internal/core/domain"
)

func TestResolveArtifactsSaysWhenAFileIsOutsideTheReportFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "results")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	report := `{"framework":"cypress","suites":[{"name":"s","cases":[{"name":"t","status":"passed",
		"attachments":[{"name":"clip","mimeType":"video/mp4","localVideoPath":"../elsewhere.mp4"}]}]}]}`
	for path, content := range map[string]string{
		filepath.Join(root, "elsewhere.mp4"): "x",
		filepath.Join(dir, "report.json"):    report,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	suite, err := qualflare.New().ParsePath(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	sender := &videoStubSender{storageKeyOut: "key"}
	warn := &strings.Builder{}
	svc := &ReportService{sender: sender, config: uploadsVideo(), warn: warn}
	launch := &domain.Launch{Suites: []domain.Suite{*suite}}

	svc.resolveArtifactAttachments(context.Background(), launch)

	if len(sender.uploadCalls) != 0 {
		t.Fatalf("uploaded %v", sender.uploadCalls)
	}
	want := `skipping video attachment "clip" ("../elsewhere.mp4"): it is outside the report's folder` + "\n"
	if warn.String() != want {
		t.Errorf("warning = %q, want %q", warn.String(), want)
	}
	// Like any other file that could not be uploaded, the row stays by name.
	if atts := launch.Suites[0].Cases[0].Attachments; len(atts) != 1 || atts[0].StorageKey != "" {
		t.Errorf("attachments = %+v", atts)
	}
}

// A skipped file that would have travelled inline has no artifact kind. It is
// reported and left out, so no empty attachment is sent.
func TestResolveArtifactsLeavesOutASkippedInlineFile(t *testing.T) {
	warn := &strings.Builder{}
	svc := &ReportService{sender: &videoStubSender{}, config: uploadsVideo(), warn: warn}
	launch := &domain.Launch{Suites: []domain.Suite{{Cases: []domain.Case{{Attachments: []domain.Attachment{
		{Name: "log", SkippedPath: "a.txt", SkipReason: "it is outside the report's folder"},
	}}}}}}

	svc.resolveArtifactAttachments(context.Background(), launch)

	want := `skipping attachment "log" ("a.txt"): it is outside the report's folder` + "\n"
	if warn.String() != want {
		t.Errorf("warning = %q, want %q", warn.String(), want)
	}
	if atts := launch.Suites[0].Cases[0].Attachments; len(atts) != 0 {
		t.Errorf("attachments = %+v", atts)
	}
}
