package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"qualflare-cli/internal/config"
	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/core/ports"
)

// TestDedupeFiles (BUG-40) ensures a file passed twice — directly or via
// overlapping globs / "./x" vs "x" — is only counted once, preserving order.
func TestDedupeFiles(t *testing.T) {
	in := []string{"results.xml", "./results.xml", "other.xml", "results.xml"}
	out := dedupeFiles(in)
	if len(out) != 2 {
		t.Fatalf("got %d files, want 2 (deduped): %v", len(out), out)
	}
	if out[0] != "results.xml" || out[1] != "other.xml" {
		t.Fatalf("order/content wrong: %v", out)
	}
}

// TestStorageFullWarningHasPrefix: every warning starts with "warning: ", the
// storage-full line included.
func TestStorageFullWarningHasPrefix(t *testing.T) {
	svc, warn := refusalSvc(&stubSender{})
	r := &uploadRefusal{}
	r.observe(storageFull(), 10)
	r.countNotUploaded(2)

	svc.warnStorageFull(r)

	if got := warn.String(); !strings.HasPrefix(got, "warning: storage is full:") {
		t.Errorf("line = %q, want it to start with %q", got, "warning: storage is full:")
	}
}

// mixedSuites is one suite whose counts differ from each other, so a summary
// that swaps two of them fails.
func mixedSuites() *domain.Suite {
	return &domain.Suite{
		Name:       "mixed",
		TotalTests: 6,
		Passed:     2,
		Failed:     1,
		Skipped:    2,
		Errors:     1,
		Cases: []domain.Case{
			{Name: "a", Status: domain.StatusPassed},
			{Name: "b", Status: domain.StatusPassed},
			{Name: "c", Status: domain.StatusFailed},
			{Name: "d", Status: domain.StatusSkipped},
			{Name: "e", Status: domain.StatusSkipped},
			{Name: "f", Status: domain.StatusError},
		},
	}
}

func TestProcessTestResults_ReturnsUploadSummary(t *testing.T) {
	dir := t.TempDir()
	f := writeFile(t, dir, "r.xml", "<x/>")
	newSvc := func(cfg *config.Config) (*ReportService, *stubSender) {
		parser := &stubParser{framework: domain.FrameworkJUnit, suite: mixedSuites()}
		fac := &stubFactory{parsers: map[domain.Framework]ports.Parser{domain.FrameworkJUnit: parser}}
		sender := &stubSender{seq: 42}
		return NewReportService(fac, sender, cfg), sender
	}
	counts := ports.UploadSummary{Total: 6, Passed: 2, Failed: 1, Skipped: 2, Errors: 1}

	t.Run("upload carries the launch seq and the counts", func(t *testing.T) {
		s, _ := newSvc(config.DefaultConfig())
		got, err := s.ProcessTestResults(context.Background(), []string{f}, domain.FrameworkJUnit)
		if err != nil {
			t.Fatalf("ProcessTestResults() error = %v", err)
		}
		want := counts
		want.Launch = 42
		if got != want {
			t.Errorf("summary = %+v, want %+v", got, want)
		}
	})

	t.Run("dry run returns the counts with launch 0", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.DryRun = true
		s, sender := newSvc(cfg)
		got, err := s.ProcessTestResults(context.Background(), []string{f}, domain.FrameworkJUnit)
		if err != nil {
			t.Fatalf("ProcessTestResults() error = %v", err)
		}
		if got != counts {
			t.Errorf("summary = %+v, want %+v", got, counts)
		}
		if sender.sent != 0 {
			t.Errorf("sender called %d times under --dry-run, want 0", sender.sent)
		}
	})

	// A refused send still returns what was parsed, so collect can report the
	// counts of results that were not uploaded (--warn-on-plan-limit).
	t.Run("send failure keeps the counts, launch 0", func(t *testing.T) {
		s, sender := newSvc(config.DefaultConfig())
		sender.err = errors.New("upload failed")
		got, err := s.ProcessTestResults(context.Background(), []string{f}, domain.FrameworkJUnit)
		if err == nil {
			t.Fatal("ProcessTestResults() error = nil, want the send error")
		}
		if got != counts {
			t.Errorf("summary = %+v, want %+v", got, counts)
		}
	})
}

// emptySvc is a service over one parsed suite with no tests, as a
// `<testsuites></testsuites>` report gives.
func emptySvc(t *testing.T, cfg *config.Config) (*ReportService, *stubSender, string) {
	t.Helper()
	f := writeFile(t, t.TempDir(), "r.xml", "<testsuites></testsuites>")
	parser := &stubParser{framework: domain.FrameworkJUnit, suite: &domain.Suite{Name: "empty"}}
	fac := &stubFactory{parsers: map[domain.Framework]ports.Parser{domain.FrameworkJUnit: parser}}
	sender := &stubSender{seq: 1}
	return NewReportService(fac, sender, cfg), sender, f
}

// A report set with no tests is not uploaded unless AllowEmpty says it is
// expected: a stale empty file would otherwise become an empty launch.
func TestProcessTestResults_EmptyReportNotUploaded(t *testing.T) {
	t.Run("refused by default", func(t *testing.T) {
		s, sender, f := emptySvc(t, config.DefaultConfig())
		_, err := s.ProcessTestResults(context.Background(), []string{f}, domain.FrameworkJUnit)
		if !errors.Is(err, ports.ErrNoTests) {
			t.Fatalf("ProcessTestResults() error = %v, want ports.ErrNoTests", err)
		}
		const want = "no tests found in 1 file(s) (0 tests); nothing was uploaded. " +
			"Pass --allow-empty if an empty report is expected"
		if err.Error() != want {
			t.Errorf("error = %q, want %q", err, want)
		}
		if sender.sent != 0 {
			t.Errorf("sender called %d times, want 0", sender.sent)
		}
	})

	t.Run("uploaded with AllowEmpty", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.SetAllowEmpty(true)
		s, sender, f := emptySvc(t, cfg)
		got, err := s.ProcessTestResults(context.Background(), []string{f}, domain.FrameworkJUnit)
		if err != nil {
			t.Fatalf("ProcessTestResults() error = %v", err)
		}
		if sender.sent != 1 {
			t.Errorf("sender called %d times, want 1", sender.sent)
		}
		if got.Total != 0 || got.Launch != 1 {
			t.Errorf("summary = %+v, want 0 tests in launch 1", got)
		}
	})
}

// A dry run previews the real run's verdict, so an empty report fails it too.
func TestProcessTestResults_EmptyDryRunFails(t *testing.T) {
	t.Run("refused by default", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.SetDryRun(true)
		s, _, f := emptySvc(t, cfg)
		_, err := s.ProcessTestResults(context.Background(), []string{f}, domain.FrameworkJUnit)
		if !errors.Is(err, ports.ErrNoTests) {
			t.Fatalf("ProcessTestResults() error = %v, want ports.ErrNoTests", err)
		}
	})

	t.Run("passes with AllowEmpty", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.SetDryRun(true)
		cfg.SetAllowEmpty(true)
		s, sender, f := emptySvc(t, cfg)
		got, err := s.ProcessTestResults(context.Background(), []string{f}, domain.FrameworkJUnit)
		if err != nil {
			t.Fatalf("ProcessTestResults() error = %v", err)
		}
		if got.Total != 0 {
			t.Errorf("Total = %d, want 0", got.Total)
		}
		if sender.sent != 0 {
			t.Errorf("a dry run sent %d reports, want 0", sender.sent)
		}
	})
}
