// Package config holds runtime configuration and loads it from env vars.
package config

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/git"
	"qualflare-cli/internal/oauth"
	"qualflare-cli/internal/version"
)

const (
	maxRetryCount = 10
	MaxFileSize   = 100 * 1024 * 1024 // 100 MB
)

const defaultAPIEndpoint = "https://api.qualflare.com"

var apiEndpoint = defaultAPIEndpoint

// Config holds the application configuration
type Config struct {
	// API settings
	APIKey string
	// EnvToken is QF_TOKEN, whitespace-trimmed; "" when unset or blank. It is
	// held in memory only, takes precedence over the auth store, and is never
	// written to disk (D9).
	EnvToken string
	// APIEndpoint is the API base URL; empty means the built-in default.
	// QF_API_URL sets it.
	APIEndpoint string

	// Project settings
	Environment string
	// UploadArtifacts is the set of artifact kinds `collect` may upload
	// (domain.ArtifactKind*). Defaults to {image}: a video or trace is the
	// largest thing in a report by an order of magnitude, so uploading one
	// should be a choice rather than a surprise on the bill, while a screenshot
	// is small and was never opt-in to begin with. --upload-artifacts /
	// QF_UPLOAD_ARTIFACTS add kinds; "none" declines every kind.
	UploadArtifacts map[string]bool
	// ArtifactsDir is --artifacts-dir: a directory of artifacts a framework left
	// on disk, matched to the cases in the report being uploaded and attached.
	// Empty means the flag was not passed, so nothing is scanned — attaching
	// files from a directory nobody named is how a stale run's video ends up
	// on today's launch.
	ArtifactsDir string
	// environmentSet records that the user chose the environment themselves —
	// a --environment flag or QF_ENVIRONMENT — rather than it still holding
	// DefaultConfig's "development". A report file's own environment fills in
	// only when the user did NOT choose, so this is what keeps an explicit
	// choice winning over whatever the reporter happened to write.
	environmentSet bool
	// platformSet mirrors environmentSet for the platform: --platform or
	// QF_PLATFORM means the user chose, and a report's own platform must not
	// override that. Without the flag, DefaultConfig's "api" is
	// indistinguishable from a deliberate --platform api.
	platformSet bool
	Language    string
	Platform    string
	Milestone   int64

	// Git information
	Branch string
	Commit string
	// CIRun is the CI run this command runs in, for a report that doesn't name its own.
	CIRun domain.CIRun
	// CommitMessage is the full message of Commit; the server keeps its first line.
	CommitMessage string

	// Retry settings
	RetryMax       int
	RetryBaseDelay time.Duration
	RetryMaxDelay  time.Duration

	// Request settings
	Timeout time.Duration

	// Output settings
	Verbose bool
	Quiet   bool
	DryRun  bool
	Debug   bool
	// Shard is mechanism B (opt-in, explicit) for populating Case.ShardIndex:
	// when set with 2+ input files, every case from file i is tagged
	// shard_index = i (0-based), overwriting any value another mechanism set.
	Shard bool
	// NoCaptureOutput suppresses uploading captured stdout/stderr (JUnit
	// system-out/system-err) — the streams most likely to contain secrets an
	// environment printed during a test run. Test status and failure messages are
	// still uploaded; only the bulk captured output is dropped (SEC-04).
	NoCaptureOutput bool
	// WarnOnPlanLimit is QF_WARN_ON_PLAN_LIMIT, the default of collect's
	// --warn-on-plan-limit: an upload refused because of a plan limit warns
	// instead of failing the command.
	WarnOnPlanLimit bool
	// AllowEmptyReports is --allow-empty or QF_ALLOW_EMPTY: a report set with
	// no tests may be uploaded, and validate accepts a file with no tests.
	AllowEmptyReports bool
}

// DefaultConfig returns the default configuration
func DefaultConfig() *Config {
	return &Config{
		APIKey:      "",
		Environment: "development",
		// Images upload by default; video and trace stay opt-in. See
		// domain.ArtifactKindImage for why the two differ.
		UploadArtifacts: domain.DefaultArtifactKinds(),
		Language:        "en-US",
		Platform:        "api", // backward-compatible default; override with --platform / QF_PLATFORM
		Branch:          "",
		Commit:          "",
		RetryMax:        3,
		RetryBaseDelay:  1 * time.Second,
		RetryMaxDelay:   30 * time.Second,
		// 120s (not 30s): the server's own /collect DB budget is ~30s, so a 30s client
		// deadline had zero headroom — a large upload that legitimately took ~30s
		// server-side would trip the client timeout at the same moment, failing an
		// upload the server was about to accept (BUG-27). 120s leaves room for retries.
		Timeout: 120 * time.Second,
		Verbose: false,
		Quiet:   false,
		DryRun:  false,
	}
}

// NewConfig creates a new configuration instance with environment variable overrides
func NewConfig() (*Config, error) {
	cfg := DefaultConfig()
	if err := cfg.LoadFromEnv(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadFromEnv loads configuration from environment variables.
// Note: QF_API_KEY is intentionally NOT read here. A token comes from QF_TOKEN
// (EnvToken, never saved) or from the auth store via `qf login <identifier>`.
//
// QF_API_URL overrides the API endpoint. It must be https, or http on a loopback
// host; anything else is returned as an error rather than ignored, because a
// token sent to a mistyped or plaintext endpoint is worse than a refusal.
func (c *Config) LoadFromEnv() error {
	if raw := os.Getenv("QF_API_URL"); raw != "" {
		endpoint, err := parseAPIURL(raw)
		if err != nil {
			return err
		}
		c.APIEndpoint = endpoint
	}
	c.EnvToken = strings.TrimSpace(os.Getenv("QF_TOKEN"))
	if os.Getenv("QF_ENVIRONMENT") != "" {
		c.environmentSet = true
	}
	if os.Getenv("QF_PLATFORM") != "" {
		c.platformSet = true
	}
	envString(&c.Environment, "QF_ENVIRONMENT")
	envArtifactKinds(&c.UploadArtifacts, "QF_UPLOAD_ARTIFACTS")
	envString(&c.Language, "QF_LANGUAGE")
	envString(&c.Platform, "QF_PLATFORM")
	// A milestone sequence number is 1-based, so 0 and negatives are rejected.
	envInt64(&c.Milestone, "QF_MILESTONE", 1)

	// Git information from CI env vars only. Local git-subprocess detection is
	// deferred to DetectGit() so it runs once, for `collect` — not on every
	// invocation (version/help/login/logout all forked two `git` processes) (BUG-39).
	c.Branch = getFirstEnv("QF_BRANCH", "GIT_BRANCH", "GITHUB_REF_NAME", "CI_COMMIT_REF_NAME", "BITBUCKET_BRANCH")
	c.Commit = getFirstEnv("QF_COMMIT", "GIT_COMMIT", "GITHUB_SHA", "CI_COMMIT_SHA", "BITBUCKET_COMMIT")

	// Retry settings. 0 retries is a legitimate choice, unlike a 0 milestone.
	envInt(&c.RetryMax, "QF_RETRY_MAX", 0)
	envDuration(&c.RetryBaseDelay, "QF_RETRY_DELAY")
	envDuration(&c.RetryMaxDelay, "QF_RETRY_MAX_DELAY")

	// Request settings
	envDuration(&c.Timeout, "QF_TIMEOUT")

	// Output settings
	envBool(&c.Verbose, "QF_VERBOSE")
	envBool(&c.Quiet, "QF_QUIET")
	envBool(&c.Debug, "QF_DEBUG")
	envBool(&c.NoCaptureOutput, "QF_NO_CAPTURE_OUTPUT")
	envBool(&c.WarnOnPlanLimit, "QF_WARN_ON_PLAN_LIMIT")
	envBool(&c.AllowEmptyReports, "QF_ALLOW_EMPTY")
	return nil
}

// parseAPIURL validates a QF_API_URL value and returns it without a trailing slash.
func parseAPIURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("invalid QF_API_URL %q: want an https URL with a host", shownAPIURL(raw))
	}
	switch u.Scheme {
	case "https":
	case "http":
		switch strings.ToLower(u.Hostname()) {
		case "127.0.0.1", "::1", "localhost":
		default:
			return "", fmt.Errorf("invalid QF_API_URL %q: http is only allowed for a loopback host (127.0.0.1, ::1, localhost); use https", shownAPIURL(raw))
		}
	default:
		return "", fmt.Errorf("invalid QF_API_URL %q: scheme must be https", shownAPIURL(raw))
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// shownAPIURL is raw as an error may echo it: everything between the scheme and the
// last "@" (user:password, or a token written as the user name) becomes "***", so a
// refused value never puts its credentials in a terminal, a log or a Tern pane. It
// works on the text, not a parsed URL: a value that fails to parse is echoed too, and
// an unescaped "/" or "#" in a password moves where a parser thinks the host starts.
func shownAPIURL(raw string) string {
	at := strings.LastIndex(raw, "@")
	if at < 0 {
		return raw
	}
	start := 0
	if i := strings.Index(raw, "://"); i >= 0 && i < at {
		start = i + len("://")
	}
	return raw[:start] + "***" + raw[at:]
}

// The env* helpers share one rule: an unset, empty, or unparseable variable leaves the
// destination alone, so a bad value degrades to the existing default rather than
// zeroing a setting or failing the whole invocation.

func envString(dst *string, key string) {
	if v := os.Getenv(key); v != "" {
		*dst = v
	}
}

// envInt64 assigns only when the value parses and is at least minValue.
func envInt64(dst *int64, key string, minValue int64) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= minValue {
			*dst = n
		}
	}
}

// envInt assigns only when the value parses and is at least minValue.
func envInt(dst *int, key string, minValue int) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= minValue {
			*dst = n
		}
	}
}

func envDuration(dst *time.Duration, key string) {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			*dst = d
		}
	}
}

// envBool only ever turns a flag on: these mirror boolean CLI flags that default to
// false, so an absent or falsey variable must not clear a value set elsewhere.
func envBool(dst *bool, key string) {
	if isTruthy(os.Getenv(key)) {
		*dst = true
	}
}

// DetectGit fills Branch/Commit from the local git repo when CI env vars did not
// already supply them, and fills CommitMessage from the environment, GitHub's event
// file or git. It also reads the CI run. It may shell out to `git`, so it is invoked explicitly by the
// `collect` path rather than on every CLI invocation (BUG-39).
func (c *Config) DetectGit() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if c.Branch == "" {
		c.Branch = git.DetectBranch(ctx)
	}
	if c.Commit == "" {
		c.Commit = git.DetectCommit(ctx)
	}
	if c.CommitMessage == "" {
		c.CommitMessage = detectCommitMessage(os.Getenv, os.ReadFile, func(sha string) string {
			return git.CommitMessage(ctx, sha)
		}, c.Commit)
	}
	c.CIRun = detectCIRun(os.Getenv, os.ReadFile)
}

// SetAPIKey sets the API key
func (c *Config) SetAPIKey(key string) {
	if key != "" {
		c.APIKey = key
	}
}

// SetEnvironment sets the environment
func (c *Config) SetEnvironment(env string) {
	if env != "" {
		c.Environment = env
		c.environmentSet = true
	}
}

// SetLanguage sets the language
func (c *Config) SetLanguage(language string) {
	if language != "" {
		c.Language = language
	}
}

// SetPlatform sets the platform (skips empty so an unset flag doesn't clobber
// the env var / default, matching SetEnvironment).
func (c *Config) SetPlatform(platform string) {
	if platform != "" {
		c.Platform = platform
		c.platformSet = true
	}
}

// apiPlatforms is the closed set the API accepts (`oneof=android ios desktop web
// api`, and required). A report's platform is only worth adopting if it is one of
// these: the alternative is sending a value that 422s the entire upload, which is
// worse than the wrong-but-accepted "api" default.
var apiPlatforms = map[string]bool{
	"android": true, "ios": true, "desktop": true, "web": true, "api": true,
}

// SetPlatformFallback applies a platform discovered in a report file. It yields to
// --platform and QF_PLATFORM, and ignores anything outside the API's enum.
//
// Without it every launch from a native reporter was labelled "api" — the CLI's
// backward-compatible default — however clearly the report said ios or android.
//
// It reports whether the value was adopted, so the caller can drop the duplicate
// launch property. A value it declined (a Selenium suite's "linux", say) must stay
// a property: that is the only place it would otherwise survive.
func (c *Config) SetPlatformFallback(platform string) bool {
	if platform == "" || c.platformSet || !apiPlatforms[strings.ToLower(platform)] {
		return false
	}
	c.Platform = strings.ToLower(platform)
	return true
}

// SetMilestone sets the milestone sequence number (skips 0 = unset).
func (c *Config) SetMilestone(milestone int64) {
	if milestone > 0 {
		c.Milestone = milestone
	}
}

// SetBranch sets the git branch
func (c *Config) SetBranch(branch string) {
	if branch != "" {
		c.Branch = branch
	}
}

// SetCommit sets the git commit
func (c *Config) SetCommit(commit string) {
	if commit != "" {
		c.Commit = commit
	}
}

// SetTimeout sets the request timeout
func (c *Config) SetTimeout(timeout time.Duration) {
	if timeout > 0 {
		c.Timeout = timeout
	}
}

// SetVerbose sets verbose mode
func (c *Config) SetVerbose(verbose bool) {
	c.Verbose = verbose
}

// SetQuiet sets quiet mode
func (c *Config) SetQuiet(quiet bool) {
	c.Quiet = quiet
}

// SetDryRun sets dry run mode
func (c *Config) SetDryRun(dryRun bool) {
	c.DryRun = dryRun
}

// SetShard sets shard mode
func (c *Config) SetShard(shard bool) {
	c.Shard = shard
}

// SetAllowEmpty sets whether a report set with no tests is accepted
func (c *Config) SetAllowEmpty(allow bool) {
	c.AllowEmptyReports = allow
}

// GetAPIKey returns the API key
func (c *Config) GetAPIKey() string {
	return c.APIKey
}

// GetAPIEndpoint returns the API endpoint
func (c *Config) GetAPIEndpoint() string {
	if c.APIEndpoint != "" {
		return c.APIEndpoint
	}
	return apiEndpoint
}

// UsesDefaultEndpoint reports whether requests go to the built-in API origin:
// QF_API_URL is unset, or names that same origin.
func (c *Config) UsesDefaultEndpoint() bool {
	return c.APIEndpoint == "" || oauth.SameOrigin(c.APIEndpoint, apiEndpoint)
}

// GetEnvironment returns the environment
func (c *Config) GetEnvironment() string {
	return c.Environment
}

// IsEnvironmentSet reports whether the environment came from the user (flag or
// QF_ENVIRONMENT) rather than the built-in default.
func (c *Config) IsEnvironmentSet() bool {
	return c.environmentSet
}

// SetEnvironmentFallback applies an environment discovered in a report file.
// It yields to a flag or QF_ENVIRONMENT, which is the whole point: the person
// running the upload outranks the file being uploaded.
func (c *Config) SetEnvironmentFallback(env string) {
	if env != "" && !c.environmentSet {
		c.Environment = env
	}
}

// GetLanguage returns the language
func (c *Config) GetLanguage() string {
	return c.Language
}

// GetPlatform returns the platform (android/ios/desktop/web/api).
func (c *Config) GetPlatform() string {
	return c.Platform
}

// GetMilestone returns the milestone sequence number (0 = none).
func (c *Config) GetMilestone() int64 {
	return c.Milestone
}

// GetMaxFileSize returns the per-file upload size cap. Exposed via the provider
// so the core service does not import this concrete config package (ARCH-02).
func (c *Config) GetMaxFileSize() int64 {
	return MaxFileSize
}

// GetCLIVersion returns the build version string.
func (c *Config) GetCLIVersion() string {
	return version.Version
}

// GetBranch returns the git branch
func (c *Config) GetBranch() string {
	return c.Branch
}

// GetCommit returns the git commit
func (c *Config) GetCommit() string {
	return c.Commit
}

// GetCIRun returns the CI run this command runs in, or the zero value outside of one
func (c *Config) GetCIRun() domain.CIRun {
	return c.CIRun
}

// GetCommitMessage returns the full message of the git commit, or "" when unknown
func (c *Config) GetCommitMessage() string {
	return c.CommitMessage
}

// GetRetryConfig returns retry configuration
func (c *Config) GetRetryConfig() (retryMax int, baseDelay, maxDelay time.Duration) {
	return c.RetryMax, c.RetryBaseDelay, c.RetryMaxDelay
}

// GetTimeout returns the request timeout
func (c *Config) GetTimeout() time.Duration {
	return c.Timeout
}

// IsVerbose returns whether verbose mode is enabled
func (c *Config) IsVerbose() bool {
	return c.Verbose
}

// IsQuiet returns whether quiet mode is enabled
func (c *Config) IsQuiet() bool {
	return c.Quiet
}

// IsDebug returns whether debug (full request/response logging) is enabled.
func (c *Config) IsDebug() bool {
	return c.Debug
}

// IsNoCaptureOutput returns whether captured stdout/stderr (system-out/system-err)
// must be dropped before the report is sent (SEC-04).
func (c *Config) IsNoCaptureOutput() bool {
	return c.NoCaptureOutput
}

// IsDryRun returns whether dry run mode is enabled
func (c *Config) IsDryRun() bool {
	return c.DryRun
}

// IsShard returns whether shard mode is enabled
func (c *Config) IsShard() bool {
	return c.Shard
}

// AllowEmpty returns whether a report set with no tests is accepted
func (c *Config) AllowEmpty() bool {
	return c.AllowEmptyReports
}

// GetArtifactsDir returns the --artifacts-dir value, or "" when it was not
// passed (meaning: scan nothing).
func (c *Config) GetArtifactsDir() string {
	return c.ArtifactsDir
}

// NoTokenMessage is the error a command that needs a token shows when none
// is loaded. It names both ways to supply one and never shows the token as an
// argument (CLI-003).
const NoTokenMessage = "no token loaded: set QF_TOKEN in the environment, or run 'qf login <identifier>' " +
	"(the token is read from a prompt or standard input, never as an argument; qf login no longer reads QF_TOKEN)"

// Validate validates the configuration
func (c *Config) Validate() error {
	if !c.DryRun && c.APIKey == "" {
		return &ValidationError{
			Field:   "api_key",
			Message: NoTokenMessage,
		}
	}
	if c.RetryMax > maxRetryCount {
		c.RetryMax = maxRetryCount
	}
	if c.Timeout <= 0 {
		c.Timeout = 120 * time.Second
	}
	if c.RetryBaseDelay <= 0 {
		c.RetryBaseDelay = 1 * time.Second
	}
	if c.RetryMaxDelay <= 0 {
		c.RetryMaxDelay = 30 * time.Second
	}
	return nil
}

// ValidationError represents a configuration validation error
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return e.Message
}

// getFirstEnv returns the first non-empty environment variable value
func getFirstEnv(keys ...string) string {
	for _, key := range keys {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	return ""
}

// SetUploadArtifacts records the kinds --upload-artifacts asked for.
//
// NIL means the flag was absent and the default set stands. A non-nil EMPTY
// set is "none" -- an explicit refusal of everything, including the kinds that
// default to on -- and must not be mistaken for absence, which is why this
// tests for nil rather than length.
//
// A named list ADDS to the defaults rather than replacing them, so
// `--upload-artifacts=video` means "video as well", not "video instead of the
// screenshots I was already getting". Turning a default kind off is what
// "none" is for.
func (c *Config) SetUploadArtifacts(kinds map[string]bool) {
	if kinds == nil {
		return
	}
	if len(kinds) == 0 {
		c.UploadArtifacts = map[string]bool{}
		return
	}
	merged := domain.DefaultArtifactKinds()
	for k := range kinds {
		merged[k] = true
	}
	c.UploadArtifacts = merged
}

// IsArtifactUploadEnabled reports whether `collect` may upload this artifact
// kind. Unknown kinds are false — the flag parser rejects a typo up front, so
// reaching here with one means a caller invented it.
func (c *Config) IsArtifactUploadEnabled(kind string) bool {
	return c.UploadArtifacts[kind]
}

// ParseArtifactKinds turns a comma-separated --upload-artifacts value into a
// set, rejecting anything not in valid. A typo must fail loudly: silently
// uploading nothing because someone wrote "vidoe" is the exact surprise this
// flag exists to prevent.
func ParseArtifactKinds(raw string, valid []string) (map[string]bool, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	allowed := make(map[string]bool, len(valid))
	for _, v := range valid {
		allowed[v] = true
	}
	out := make(map[string]bool)
	sawNone := false
	for _, part := range strings.Split(raw, ",") {
		kind := strings.ToLower(strings.TrimSpace(part))
		if kind == "" {
			continue
		}
		if kind == domain.ArtifactKindNone {
			sawNone = true
			continue
		}
		if !allowed[kind] {
			return nil, fmt.Errorf("unknown artifact kind %q: must be one of %s, or %q to upload none",
				kind, strings.Join(valid, ", "), domain.ArtifactKindNone)
		}
		out[kind] = true
	}
	// "none" alongside a kind asks for two opposite things. Rejecting is the
	// only safe reading: silently letting either win would upload artifacts
	// someone declined, or drop ones they asked for.
	if sawNone && len(out) > 0 {
		return nil, fmt.Errorf("artifact kind %q cannot be combined with other kinds", domain.ArtifactKindNone)
	}
	// A non-nil empty set is what distinguishes "none" (decline everything,
	// including the kinds that default to on) from an absent flag (nil).
	return out, nil
}

// envArtifactKinds mirrors envString for the artifact set. An unparseable value
// is ignored rather than fatal, matching envInt64: an env var is often set once
// in CI and a hard failure there is worse than the documented default.
func envArtifactKinds(dst *map[string]bool, key string) {
	v := os.Getenv(key)
	if v == "" {
		return
	}
	// domain.AllArtifactKinds() rather than a literal list: this used to
	// hardcode {"video", "trace"}, so adding a kind silently made it
	// unsettable through the environment while the flag accepted it.
	kinds, err := ParseArtifactKinds(v, domain.AllArtifactKinds())
	if err != nil {
		return
	}
	if kinds == nil {
		return
	}
	if len(kinds) == 0 {
		*dst = map[string]bool{}
		return
	}
	merged := domain.DefaultArtifactKinds()
	for k := range kinds {
		merged[k] = true
	}
	*dst = merged
}
