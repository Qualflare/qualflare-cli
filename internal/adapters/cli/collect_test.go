package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qualflare-cli/internal/config"
	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/core/ports"
	"qualflare-cli/internal/exitcode"
)

// --- the units extracted from runCollect ----------------------------------------------

func TestValidatePlatform(t *testing.T) {
	for _, p := range []string{"android", "ios", "desktop", "web", "api"} {
		if err := validatePlatform(p); err != nil {
			t.Errorf("validatePlatform(%q) = %v, want nil", p, err)
		}
	}
	// Empty means "not set" — the server applies its own default.
	if err := validatePlatform(""); err != nil {
		t.Errorf("validatePlatform(\"\") = %v, want nil", err)
	}
	// The check exists so a typo fails here rather than as a 400 on the whole upload,
	// so the message must name the accepted values.
	for _, p := range []string{"Android", "linux", "macos", " web"} {
		err := validatePlatform(p)
		if err == nil {
			t.Errorf("validatePlatform(%q) = nil, want an error", p)
			continue
		}
		if !strings.Contains(err.Error(), "android, ios, desktop, web, api") {
			t.Errorf("validatePlatform(%q) message does not list the valid values: %v", p, err)
		}
	}
}

// applyCollectOptions must not clobber values that env/CI detection already supplied
// when the corresponding flag is unset — the setters are the guard, this pins it.
func TestApplyCollectOptions(t *testing.T) {
	t.Run("applies set values", func(t *testing.T) {
		cfg := config.DefaultConfig()
		_ = applyCollectOptions(cfg, collectOptions{
			environment: "staging",
			language:    "en-GB",
			platform:    "web",
			branch:      "feature/x",
			commit:      "cafe123",
			timeout:     42 * time.Second,
			dryRun:      true,
			shard:       true,
		})
		if cfg.GetEnvironment() != "staging" || cfg.GetLanguage() != "en-GB" {
			t.Errorf("environment/language = %q/%q", cfg.GetEnvironment(), cfg.GetLanguage())
		}
		if cfg.GetBranch() != "feature/x" || cfg.GetCommit() != "cafe123" {
			t.Errorf("branch/commit = %q/%q", cfg.GetBranch(), cfg.GetCommit())
		}
		if cfg.GetTimeout() != 42*time.Second || !cfg.IsDryRun() {
			t.Errorf("timeout/dryRun = %v/%v", cfg.GetTimeout(), cfg.IsDryRun())
		}
		if !cfg.IsShard() {
			t.Error("shard = false, want true")
		}
	})

	t.Run("unset flags leave detected values intact", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Environment = "from-ci"
		cfg.Branch = "main"
		cfg.Commit = "abc"
		before := cfg.GetTimeout()

		_ = applyCollectOptions(cfg, collectOptions{}) // every field zero

		if cfg.GetEnvironment() != "from-ci" || cfg.GetBranch() != "main" || cfg.GetCommit() != "abc" {
			t.Errorf("detected values clobbered: env=%q branch=%q commit=%q",
				cfg.GetEnvironment(), cfg.GetBranch(), cfg.GetCommit())
		}
		if cfg.GetTimeout() != before {
			t.Errorf("timeout = %v, want the default %v preserved", cfg.GetTimeout(), before)
		}
		if cfg.IsShard() {
			t.Error("shard = true, want false (unset flag)")
		}
	})
}

// An unset --timeout must not beat QF_TIMEOUT (CLI-001): the flag defaults to 0,
// which SetTimeout ignores, so the env value (or the config's 120s) stays in force.
func TestCollectTimeout_FlagDefaultFallsThroughToEnv(t *testing.T) {
	t.Setenv("QF_TIMEOUT", "300s")

	cfg, err := config.NewConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyCollectOptions(cfg, collectOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := cfg.GetTimeout(); got != 300*time.Second {
		t.Errorf("unset flag: timeout = %v, want QF_TIMEOUT's 5m0s", got)
	}

	if err := applyCollectOptions(cfg, collectOptions{timeout: 45 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if got := cfg.GetTimeout(); got != 45*time.Second {
		t.Errorf("explicit flag: timeout = %v, want 45s", got)
	}

	flag := NewCLI(&stubReportService{}, cfg, nil, nil, nil).createCollectCommand().Flags().Lookup("timeout")
	if flag == nil {
		t.Fatal("collect has no --timeout flag")
	}
	if flag.DefValue != "0s" {
		t.Errorf("--timeout default = %q, want \"0s\" (fall through to QF_TIMEOUT or 2m)", flag.DefValue)
	}
}

func TestVerifyFilesExist(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.xml")
	if err := os.WriteFile(a, []byte("<x/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "gone.xml")

	if err := verifyFilesExist([]string{a}); err != nil {
		t.Errorf("verifyFilesExist(existing) = %v, want nil", err)
	}
	if err := verifyFilesExist(nil); err != nil {
		t.Errorf("verifyFilesExist(nil) = %v, want nil", err)
	}

	// Fails on the first missing path, and names it — uploading a partial set silently
	// would be worse than refusing.
	err := verifyFilesExist([]string{a, missing})
	if err == nil {
		t.Fatal("verifyFilesExist(missing) = nil, want an error")
	}
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("error %q does not name the missing file", err)
	}
}

func TestResolveFramework(t *testing.T) {
	// Empty means auto-detect per file.
	if fw, err := resolveFramework(""); err != nil || fw != "" {
		t.Errorf("resolveFramework(\"\") = %q, %v; want \"\", nil", fw, err)
	}
	// Case is normalised, so --format JUnit works.
	for _, in := range []string{"junit", "JUnit", "JUNIT"} {
		fw, err := resolveFramework(in)
		if err != nil || fw != domain.FrameworkJUnit {
			t.Errorf("resolveFramework(%q) = %q, %v; want junit", in, fw, err)
		}
	}
	err := resolveFramework0Err(t, "nosuchframework")
	if !strings.Contains(err.Error(), "qf list-formats") {
		t.Errorf("error should point at `qf list-formats`, got %q", err)
	}
}

func resolveFramework0Err(t *testing.T, format string) error {
	t.Helper()
	_, err := resolveFramework(format)
	if err == nil {
		t.Fatalf("resolveFramework(%q) = nil error, want a failure", format)
	}
	return err
}

// API-01: --output must be rejected rather than silently ignored.
func TestValidateOutputOption(t *testing.T) {
	tests := []struct {
		name    string
		opts    collectOptions
		wantErr string
	}{
		{"unset is fine", collectOptions{}, ""},
		{"json with dry run", collectOptions{output: "json", dryRun: true}, ""},
		{"unsupported format", collectOptions{output: "yaml", dryRun: true}, "only 'json' is supported"},
		{"json without dry run prints the upload summary", collectOptions{output: "json"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateOutputOption(tt.opts)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("validateOutputOption() = %v, want nil", err)
			case tt.wantErr != "" && err == nil:
				t.Errorf("validateOutputOption() = nil, want %q", tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr):
				t.Errorf("validateOutputOption() = %q, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

// --- runCollect orchestration -----------------------------------------------------------

type stubReportService struct {
	processed  int
	parsed     int
	lastFiles  []string
	lastFW     domain.Framework
	processErr error
	parseErr   error
	launch     *domain.Launch
}

func (s *stubReportService) ProcessTestResults(_ context.Context, files []string, fw domain.Framework) (ports.UploadSummary, error) {
	s.processed++
	s.lastFiles, s.lastFW = files, fw
	return ports.UploadSummary{}, s.processErr
}

func (s *stubReportService) ParseTestResults(_ context.Context, files []string, fw domain.Framework) (*domain.Launch, error) {
	s.parsed++
	s.lastFiles, s.lastFW = files, fw
	if s.parseErr != nil {
		return nil, s.parseErr
	}
	if s.launch != nil {
		return s.launch, nil
	}
	return &domain.Launch{Framework: string(fw)}, nil
}

func (s *stubReportService) ValidateFiles(context.Context, []string, domain.Framework) ([]ports.ValidationResult, error) {
	return nil, nil
}

// newCollectCLI wires a CLI with a token already present, so runCollect gets past
// config.Validate and the test can exercise everything after it.
func newCollectCLI(t *testing.T) (*CLI, *stubReportService, string) {
	t.Helper()
	dir := t.TempDir()
	f := filepath.Join(dir, "results.xml")
	if err := os.WriteFile(f, []byte("<testsuite/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.APIKey = "qf_token"
	svc := &stubReportService{}
	return NewCLI(svc, cfg, nil, nil, nil), svc, f
}

func baseOpts() collectOptions {
	return collectOptions{timeout: 10 * time.Second}
}

func TestRunCollect_Success(t *testing.T) {
	c, svc, f := newCollectCLI(t)
	c.config.Quiet = true

	if err := c.runCollect(context.Background(), []string{f}, baseOpts()); err != nil {
		t.Fatalf("runCollect() = %v", err)
	}
	if svc.processed != 1 {
		t.Errorf("ProcessTestResults called %d times, want 1", svc.processed)
	}
	if len(svc.lastFiles) != 1 || svc.lastFiles[0] != f {
		t.Errorf("files = %v, want [%s]", svc.lastFiles, f)
	}
}

// The order of the guards is behaviour, not incidental: --platform is rejected before
// the config is touched, and a missing file is reported before --format/--output are
// looked at, so a bad path still reads as a bad path.
func TestRunCollect_ValidationOrder(t *testing.T) {
	tests := []struct {
		name    string
		files   func(existing string) []string
		mutate  func(*collectOptions)
		wantErr string
	}{
		{
			"bad platform beats everything",
			func(f string) []string { return []string{"nope.xml"} },
			func(o *collectOptions) { o.platform = "linux"; o.format = "bogus"; o.output = "yaml" },
			"invalid --platform",
		},
		{
			"missing file beats bad format",
			func(f string) []string { return []string{"definitely-missing.xml"} },
			func(o *collectOptions) { o.format = "bogus" },
			"file does not exist",
		},
		{
			"bad format beats bad output",
			func(f string) []string { return []string{f} },
			func(o *collectOptions) { o.format = "bogus"; o.output = "yaml" },
			"unsupported format",
		},
		{
			"bad output",
			func(f string) []string { return []string{f} },
			func(o *collectOptions) { o.output = "yaml"; o.dryRun = true },
			"only 'json' is supported",
		},
		{
			"glob matching nothing",
			func(f string) []string { return []string{filepath.Join(t.TempDir(), "*.nope")} },
			func(o *collectOptions) {},
			"no files match pattern",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, svc, f := newCollectCLI(t)
			c.config.Quiet = true
			opts := baseOpts()
			tt.mutate(&opts)

			err := c.runCollect(context.Background(), tt.files(f), opts)
			if err == nil {
				t.Fatalf("runCollect() = nil, want %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("runCollect() = %q, want it to mention %q", err, tt.wantErr)
			}
			if svc.processed != 0 {
				t.Error("the report was processed despite a validation failure")
			}
		})
	}
}

// A missing token must stop collect before any file work happens.
func TestRunCollect_RequiresToken(t *testing.T) {
	c, svc, f := newCollectCLI(t)
	c.config.APIKey = ""
	c.config.Quiet = true

	if err := c.runCollect(context.Background(), []string{f}, baseOpts()); err == nil {
		t.Fatal("runCollect() = nil, want a missing-token error")
	}
	if svc.processed != 0 {
		t.Error("the report was processed without a token")
	}
}

// --dry-run --output json parses and prints instead of uploading.
func TestRunCollect_DryRunJSONDoesNotUpload(t *testing.T) {
	c, svc, f := newCollectCLI(t)
	c.config.Quiet = true
	opts := baseOpts()
	opts.dryRun = true
	opts.output = "json"
	svc.launch = &domain.Launch{Suites: []domain.Suite{{Name: "s", TotalTests: 1, Passed: 1}}}

	if err := c.runCollect(context.Background(), []string{f}, opts); err != nil {
		t.Fatalf("runCollect() = %v", err)
	}
	if svc.parsed != 1 {
		t.Errorf("ParseTestResults called %d times, want 1", svc.parsed)
	}
	if svc.processed != 0 {
		t.Error("ProcessTestResults was called during a --dry-run --output json run")
	}
}

func TestRunCollect_PropagatesServiceErrors(t *testing.T) {
	t.Run("process failure", func(t *testing.T) {
		c, svc, f := newCollectCLI(t)
		c.config.Quiet = true
		svc.processErr = errors.New("upload exploded")
		err := c.runCollect(context.Background(), []string{f}, baseOpts())
		if err == nil || !strings.Contains(err.Error(), "failed to process test results") {
			t.Fatalf("runCollect() = %v, want the process failure wrapped", err)
		}
	})

	t.Run("parse failure under dry run", func(t *testing.T) {
		c, svc, f := newCollectCLI(t)
		c.config.Quiet = true
		svc.parseErr = errors.New("bad xml")
		opts := baseOpts()
		opts.dryRun = true
		opts.output = "json"
		err := c.runCollect(context.Background(), []string{f}, opts)
		if err == nil || !strings.Contains(err.Error(), "failed to parse test results") {
			t.Fatalf("runCollect() = %v, want the parse failure wrapped", err)
		}
	})
}

// --format is normalised and handed to the service; without it the service receives the
// zero value and auto-detects per file.
func TestRunCollect_PassesFrameworkThrough(t *testing.T) {
	c, svc, f := newCollectCLI(t)
	c.config.Quiet = true
	opts := baseOpts()
	opts.format = "JUnit"

	if err := c.runCollect(context.Background(), []string{f}, opts); err != nil {
		t.Fatalf("runCollect() = %v", err)
	}
	if svc.lastFW != domain.FrameworkJUnit {
		t.Errorf("framework = %q, want %q", svc.lastFW, domain.FrameworkJUnit)
	}

	c2, svc2, f2 := newCollectCLI(t)
	c2.config.Quiet = true
	if err := c2.runCollect(context.Background(), []string{f2}, baseOpts()); err != nil {
		t.Fatalf("runCollect() = %v", err)
	}
	if svc2.lastFW != "" {
		t.Errorf("framework = %q, want empty so the service auto-detects", svc2.lastFW)
	}
}

// --- --warn-on-plan-limit ---------------------------------------------------------------

// planLimitErr stands in for the HTTP client's error; ok says whether it is a
// plan-limit refusal. The full path, real client included, is covered in cmd.
type planLimitErr struct {
	reason string
	ok     bool
}

func (e *planLimitErr) Error() string                   { return "send: refused (status: 402)" }
func (e *planLimitErr) PlanLimitReason() (string, bool) { return e.reason, e.ok }

func TestRunCollect_PlanLimit(t *testing.T) {
	refusal := fmt.Errorf("wrapped: %w", &planLimitErr{reason: "Launches quota exceeded (100/100)", ok: true})

	t.Run("off by default: the refusal is an error", func(t *testing.T) {
		c, svc, f := newCollectCLI(t)
		var stderr strings.Builder
		c.errOut = &stderr
		c.config.Quiet = true
		svc.processErr = refusal

		err := c.runCollect(context.Background(), []string{f}, baseOpts())
		if !errors.Is(err, refusal) {
			t.Fatalf("runCollect() = %v, want the refusal", err)
		}
		if stderr.Len() != 0 {
			t.Errorf("unexpected warning: %q", stderr.String())
		}
	})

	t.Run("opted in: a warning replaces the error", func(t *testing.T) {
		c, svc, f := newCollectCLI(t)
		var stderr strings.Builder
		c.errOut = &stderr
		c.config.Quiet = true // the warning must survive --quiet
		svc.processErr = refusal
		opts := baseOpts()
		opts.warnOnPlanLimit = true

		if err := c.runCollect(context.Background(), []string{f}, opts); err != nil {
			t.Fatalf("runCollect() = %v, want nil", err)
		}
		for _, want := range []string{"warning: ", "NOT uploaded", "Launches quota exceeded (100/100)"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("warning %q lacks %q", stderr.String(), want)
			}
		}
	})

	t.Run("opted in: any other error still fails", func(t *testing.T) {
		for name, other := range map[string]error{
			"plain error":              errors.New("boom"),
			"error of the same family": &planLimitErr{ok: false},
		} {
			t.Run(name, func(t *testing.T) {
				c, svc, f := newCollectCLI(t)
				var stderr strings.Builder
				c.errOut = &stderr
				c.config.Quiet = true
				svc.processErr = other
				opts := baseOpts()
				opts.warnOnPlanLimit = true

				if err := c.runCollect(context.Background(), []string{f}, opts); !errors.Is(err, other) {
					t.Fatalf("runCollect() = %v, want %v", err, other)
				}
				if stderr.Len() != 0 {
					t.Errorf("unexpected warning: %q", stderr.String())
				}
			})
		}
	})
}

// The flag's default comes from the loaded config, so QF_WARN_ON_PLAN_LIMIT turns
// it on and an explicit --warn-on-plan-limit=false can still turn it off.
func TestCollectCommand_WarnOnPlanLimitDefaultsFromConfig(t *testing.T) {
	for _, want := range []bool{false, true} {
		cfg := config.DefaultConfig()
		cfg.WarnOnPlanLimit = want
		c := NewCLI(&stubReportService{}, cfg, nil, nil, nil)

		flag := c.createCollectCommand().Flags().Lookup("warn-on-plan-limit")
		if flag == nil {
			t.Fatal("collect has no --warn-on-plan-limit flag")
		}
		if got := flag.DefValue == "true"; got != want {
			t.Errorf("config %v: flag default = %q", want, flag.DefValue)
		}
	}
}

// --- --allow-empty ----------------------------------------------------------------------

// Only a given --allow-empty sets AllowEmpty: the flag's false default must not
// overwrite QF_ALLOW_EMPTY=true (the bug CLI-001 fixes for --timeout).
func TestApplyCollectOptions_AllowEmptyKeepsEnv(t *testing.T) {
	t.Setenv("QF_ALLOW_EMPTY", "true")
	cfg, err := config.NewConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyCollectOptions(cfg, collectOptions{}); err != nil {
		t.Fatal(err)
	}
	if !cfg.AllowEmpty() {
		t.Error("unset --allow-empty turned QF_ALLOW_EMPTY=true off")
	}

	t.Setenv("QF_ALLOW_EMPTY", "")
	cfg, err = config.NewConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyCollectOptions(cfg, collectOptions{allowEmpty: true}); err != nil {
		t.Fatal(err)
	}
	if !cfg.AllowEmpty() {
		t.Error("--allow-empty did not set AllowEmpty")
	}
}

// The no-tests error is the whole message, not wrapped as a processing failure.
func TestRunCollect_EmptyReportErrorIsNotWrapped(t *testing.T) {
	c, svc, f := newCollectCLI(t)
	c.config.Quiet = true
	svc.processErr = fmt.Errorf("%w in 1 file(s)", ports.ErrNoTests)

	err := c.runCollect(context.Background(), []string{f}, baseOpts())
	if !errors.Is(err, ports.ErrNoTests) {
		t.Fatalf("runCollect() = %v, want ports.ErrNoTests", err)
	}
	if err.Error() != svc.processErr.Error() {
		t.Errorf("error = %q, want %q unwrapped", err, svc.processErr)
	}
}

// --dry-run --output json takes its own path, and follows the same rule.
func TestRunCollect_EmptyDryRunJSONFails(t *testing.T) {
	c, svc, f := newCollectCLI(t)
	c.config.Quiet = true
	svc.launch = &domain.Launch{Suites: []domain.Suite{{Name: "empty"}}}
	opts := baseOpts()
	opts.dryRun = true
	opts.output = "json"

	err := c.runCollect(context.Background(), []string{f}, opts)
	if !errors.Is(err, ports.ErrNoTests) {
		t.Fatalf("runCollect() = %v, want ports.ErrNoTests", err)
	}

	opts.allowEmpty = true
	if err := c.runCollect(context.Background(), []string{f}, opts); err != nil {
		t.Fatalf("runCollect() with --allow-empty = %v, want nil", err)
	}
}

// `collect --help` lists every exit code with exitcode.Table()'s meaning, so the
// help a CI author reads cannot drift from the codes run() returns (CLI-020).
func TestCollectHelpListsEveryExitCode(t *testing.T) {
	cfg, err := config.NewConfig()
	if err != nil {
		t.Fatal(err)
	}
	help := helpOutput(t, NewCLI(&stubReportService{}, cfg, nil, nil, nil).createCollectCommand(), "--help")
	for _, e := range exitcode.Table() {
		if want := fmt.Sprintf("%d  %s", e.Code, e.Meaning); !strings.Contains(help, want) {
			t.Errorf("collect --help lacks %q:\n%s", want, help)
		}
	}
}
