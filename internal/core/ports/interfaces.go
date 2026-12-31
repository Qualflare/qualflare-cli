// Package ports declares the interfaces that connect the domain to its adapters.
package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"qualflare-cli/internal/core/domain"
	"time"
)

// Parser defines the interface for parsing test result files
type Parser interface {
	// Parse reads test results from the reader and returns a Suite
	Parse(reader io.Reader) (*domain.Suite, error)
	// GetFramework returns the framework this parser handles
	GetFramework() domain.Framework
	// SupportedFileExtensions returns file extensions this parser supports
	SupportedFileExtensions() []string
}

// PathAwareParser is an optional extension for parsers that need
// filesystem-path access beyond a single io.Reader: a directory bundle a
// plain io.Reader can't represent (XCTest's .xcresult).
//
// Opt-in: report_service.go type-asserts a Parser for this and calls
// ParsePath instead of Parse when present. Implementations own ALL their
// own I/O and must degrade gracefully — a missing external tool or
// unexpected output shape are reasons to fall back to case-level-only
// results, never reasons to fail the whole collect.
type PathAwareParser interface {
	Parser
	// ParsePath parses the test results rooted at path. path may name a
	// regular file or a directory; the implementation owns all of its own
	// I/O rather than being handed a pre-opened reader.
	ParsePath(path string) (*domain.Suite, error)
}

// ParserFactory defines the interface for creating parsers
type ParserFactory interface {
	// GetParser returns a parser for the specified framework
	GetParser(framework domain.Framework) (Parser, error)
	// DetectFramework attempts to detect the framework from a file
	DetectFramework(filename string) (domain.Framework, error)
	// DetectFrameworkFromContent attempts to detect the framework from file content
	DetectFrameworkFromContent(filename string, content []byte) (domain.Framework, error)
	// GetSupportedFrameworks returns all supported frameworks
	GetSupportedFrameworks() []domain.Framework
	// RegisterParser registers a new parser
	RegisterParser(parser Parser)
}

// ReportSender defines the interface for sending reports to the API
type ReportSender interface {
	// SendReport sends a report to the API and returns the launch's sequence
	// number from the server's answer, or 0 when the answer carries none.
	SendReport(ctx context.Context, report *domain.Launch) (LaunchRef, error)
	// UploadVideo uploads a local video file via the presigned-URL flow
	// (POST /api/v1/attachments/upload-url, then PUT the bytes) and returns
	// the resulting storageKey and the file's byte size.
	UploadVideo(ctx context.Context, localPath, mimeType string) (storageKey string, fileSize int64, err error)

	// UploadAttachment uploads one in-memory attachment through the same
	// presigned-URL flow and returns its storageKey and byte size.
	//
	// Screenshots arrive from a reporter as base64 `content` inside the report,
	// which puts them in /collect's 10MB body budget alongside the results.
	// Because collect merges every shard into ONE request, that budget is
	// exceeded by enough shards without any single reporter passing its own cap.
	// Sending the bytes out of band takes attachments out of the body entirely.
	UploadAttachment(ctx context.Context, data []byte, mimeType, filename string) (storageKey string, fileSize int64, err error)
}

// APIClient defines the interface for API communication (read + write)
type APIClient interface {
	ReportSender
	Get(ctx context.Context, path string, params url.Values) (json.RawMessage, error)
}

// ConfigProvider defines the interface for configuration
type ConfigProvider interface {
	// API settings
	GetAPIKey() string
	GetAPIEndpoint() string

	// Project settings
	GetEnvironment() string
	// SetEnvironmentFallback applies an environment recovered from a report
	// file, yielding to a --environment flag or QF_ENVIRONMENT. Without it a
	// reporter's configured environment is silently discarded and the launch
	// goes to the CLI's default instead.
	SetEnvironmentFallback(env string)
	GetLanguage() string
	GetPlatform() string
	// SetPlatformFallback applies a platform recovered from a report file,
	// yielding to --platform or QF_PLATFORM and ignoring values outside the
	// API's enum. Without it a mobile reporter's launch is labelled "api". It
	// reports whether the value was adopted.
	SetPlatformFallback(platform string) bool
	GetMilestone() int64
	GetMaxFileSize() int64
	GetCLIVersion() string

	// Git information
	GetBranch() string
	GetCommit() string
	GetCommitMessage() string
	// GetCIRun is the CI run this command runs in, the zero value outside of one.
	GetCIRun() domain.CIRun

	// Retry settings
	GetRetryConfig() (retryMax int, baseDelay, maxDelay time.Duration)

	// Request settings
	GetTimeout() time.Duration

	// Output settings
	IsVerbose() bool
	IsQuiet() bool
	IsDryRun() bool
	IsDebug() bool
	// IsNoCaptureOutput reports whether captured stdout/stderr (system-out/
	// system-err) must be stripped from the report before sending (SEC-04).
	IsNoCaptureOutput() bool
	// IsArtifactUploadEnabled reports whether `collect` may upload this heavy
	// artifact kind (domain.ArtifactKind*). Default is false for every kind:
	// --upload-artifacts / QF_UPLOAD_ARTIFACTS opt in. A gated-out artifact is
	// dropped from the payload rather than sent unresolved, since the server
	// would otherwise persist an undownloadable placeholder row.
	IsArtifactUploadEnabled(kind string) bool
	// IsShard reports whether --shard mode is enabled: every case from input
	// file i is tagged shard_index = i, overwriting any other mechanism's value.
	IsShard() bool
	// GetArtifactsDir returns the --artifacts-dir value, or "" when it was
	// not passed, meaning nothing is scanned.
	GetArtifactsDir() string
	// AllowEmpty reports whether a report set with no tests may be uploaded
	// (--allow-empty or QF_ALLOW_EMPTY=true). Without it such a run fails with
	// ErrNoTests and nothing is sent.
	AllowEmpty() bool

	// Validation
	Validate() error
}

// ReportService defines the core business logic interface
type ReportService interface {
	// ProcessTestResults parses files and sends results to the API. The summary
	// holds the parsed counts whenever parsing succeeded, even if the send then
	// failed; Launch is 0 for a dry run, a failed send, or an answer without seq.
	ProcessTestResults(ctx context.Context, files []string, framework domain.Framework) (UploadSummary, error)
	// ParseTestResults parses files and returns the parsed report without sending
	ParseTestResults(ctx context.Context, files []string, framework domain.Framework) (*domain.Launch, error)
	// ValidateFiles validates that files can be parsed
	ValidateFiles(ctx context.Context, files []string, framework domain.Framework) ([]ValidationResult, error)
}

// ErrNoTests means the report files parsed but hold no tests. collect refuses
// to upload such a set, dry run included, unless AllowEmpty: a stale empty file
// would otherwise become an empty launch. Reach it with errors.Is.
var ErrNoTests = errors.New("no tests found")

// NoTestsError is ErrNoTests worded for a collect over the given number of files.
func NoTestsError(files int) error {
	return fmt.Errorf("%w in %d file(s) (0 tests); nothing was uploaded. "+
		"Pass --allow-empty if an empty report is expected", ErrNoTests, files)
}

// ErrParse means a report file could not be read or parsed: a bad file, which
// trying again cannot fix, whatever the cause wraps. A cut-off JSON report, for
// one, fails with the io.ErrUnexpectedEOF a dropped connection gives. Reach it
// with errors.Is.
var ErrParse = errors.New("report file could not be parsed")

// ParseError is ErrParse for one file: Err is why Path could not be read or
// parsed.
type ParseError struct {
	Path string
	Err  error
}

func (e *ParseError) Error() string { return "failed to parse file " + e.Path + ": " + e.Err.Error() }

// Unwrap returns why the file could not be read or parsed.
func (e *ParseError) Unwrap() error { return e.Err }

// Is makes every ParseError an ErrParse.
func (e *ParseError) Is(target error) bool { return target == ErrParse }

// LaunchRef names the launch an upload created. Seq is 0 and URL is "" when the
// server's answer has none.
type LaunchRef struct {
	Seq int64
	URL string // opens the launch in the Qualflare app
}

// UploadSummary is what one collect run sent: the launch's sequence number
// (0 when there is none), its link (absent when there is none) and the test counts summed over every suite. The JSON
// names are the `collect --output json` line.
type UploadSummary struct {
	Launch  int64  `json:"launch"`
	URL     string `json:"url,omitempty"`
	Total   int    `json:"total"`
	Passed  int    `json:"passed"`
	Failed  int    `json:"failed"`
	Skipped int    `json:"skipped"`
	Errors  int    `json:"errors"`
}

// ValidationResult represents the result of validating a file
type ValidationResult struct {
	FilePath  string
	Valid     bool
	Framework domain.Framework
	Error     string
	TestCount int
}
