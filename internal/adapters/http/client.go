// Package http provides a resty-based HTTP client for the Qualflare API.
package http

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/core/ports"
	"qualflare-cli/internal/version"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"resty.dev/v3"
)

const (
	apiBasePath = "/api/v1"
	// The token travels as "Authorization: Bearer <token>". Earlier versions
	// sent a QF_TOKEN header, which the server still accepts from them.
	authHeader   = "Authorization"
	bearerPrefix = "Bearer "
)

// Client handles HTTP communication with the API
type Client struct {
	resty    *resty.Client
	config   ports.ConfigProvider
	endpoint string
	// warn receives operator-facing lines the server asks us to show (today: the
	// warnings on an accepted upload). It is unexported and defaults to stderr so
	// stdout stays machine-readable; tests swap in a buffer, as ReportService does
	// with its own warn writer.
	warn io.Writer

	// onUnauthorized supplies a new token after a 401 (WithUnauthorizedRetry).
	onUnauthorized UnauthorizedRetry
	// tokenMu guards token, the token onUnauthorized handed out. Once set it is
	// sent instead of the configured key, by every goroutine's requests.
	tokenMu sync.RWMutex
	token   string

	// loginHint supplies the next step a 401 error shows (WithLoginHint).
	loginHint func() string
}

// ClientOption is a function that configures the client
type ClientOption func(*Client)

// UnauthorizedRetry is called when the API answers 401, with the token the
// rejected request carried. It returns the token to retry with, "" to keep the
// 401 (nothing to refresh, as for a pasted token), or an error to return in
// place of the 401 (for instance that the sign-in has ended).
type UnauthorizedRetry func(ctx context.Context, rejected string) (string, error)

// WithUnauthorizedRetry makes a request answered 401 run once more with the
// token fn returns. One retry per request: a second 401 is the answer.
func WithUnauthorizedRetry(fn UnauthorizedRetry) ClientOption {
	return func(c *Client) { c.onUnauthorized = fn }
}

// WithLoginHint sets what a 401 error tells the user to do, for example
// "run 'qf login myapp' to sign in again". fn is called when the error is
// built; an empty answer keeps the generic hint.
func WithLoginHint(fn func() string) ClientOption {
	return func(c *Client) { c.loginHint = fn }
}

// NewHTTPClient creates a new HTTP client
func NewHTTPClient(config ports.ConfigProvider, opts ...ClientOption) *Client {
	maxRetries, baseDelay, maxDelay := config.GetRetryConfig()

	// No client-level timeout: every caller passes a context with a deadline
	// (--timeout, QF_TIMEOUT or 120s; uploadBytes' 5 minutes), and that deadline
	// alone decides when a request gives up (CLI-001).
	rc := resty.New().
		SetRetryCount(maxRetries).
		SetRetryWaitTime(baseDelay).
		SetRetryMaxWaitTime(maxDelay).
		// resty v3 refuses to retry non-idempotent methods (POST) unless this is
		// set, so without it the whole retry policy above is dead for the CLI's
		// primary job — a single transient 429/503 fails the upload (CLI-H2).
		// Safe here because SendReport sends a stable Idempotency-Key that the
		// server resolves to the existing launch, so a retry cannot double-create.
		SetRetryAllowNonIdempotent(true).
		// Do not follow redirects: the auth middleware re-runs on every hop, so
		// a redirect to a different host would forward the token to that host.
		SetRedirectPolicy(resty.RedirectNoPolicy()).
		SetHeader("User-Agent", version.UserAgent()).
		SetHeader("Accept", "application/json").
		AddRetryConditions(func(resp *resty.Response, err error) bool {
			if err != nil {
				return true
			}
			sc := resp.StatusCode()
			// resty waits as long as a 429 or 503 Retry-After asks, however
			// long that is. Waiting longer than the client's longest retry
			// delay is not worth it: fail fast, and the user (exit 7) retries
			// later (CLI-002).
			if sc == http.StatusTooManyRequests || sc == http.StatusServiceUnavailable {
				if delay, ok := parseRetryAfter(resp.Header().Get("Retry-After"), time.Now()); ok && delay > maxDelay {
					return false
				}
			}
			return sc == http.StatusTooManyRequests ||
				sc == http.StatusInternalServerError ||
				sc == http.StatusBadGateway ||
				sc == http.StatusServiceUnavailable ||
				sc == http.StatusGatewayTimeout
		})

	// --debug logs the full request/response to stderr. The OnDebugLog callback
	// runs BEFORE resty formats the output, so redacting the token header here
	// guarantees the credential never appears in the log (OBS-06).
	if config.IsDebug() {
		rc.SetDebug(true)
		rc.OnDebugLog(redactDebugLog)
	}

	c := &Client{
		resty:    rc,
		config:   config,
		endpoint: strings.TrimRight(config.GetAPIEndpoint(), "/"),
		warn:     os.Stderr,
	}

	// Add auth header middleware. It runs on every attempt, retries included,
	// so a token replaced after a 401 is picked up.
	rc.AddRequestMiddleware(func(_ *resty.Client, req *resty.Request) error {
		if token := c.currentToken(); token != "" {
			req.SetHeader(authHeader, bearerPrefix+token)
		}
		return nil
	})

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// parseRetryAfter reads a Retry-After value, integer seconds or an HTTP date,
// as the delay it asks for from now. ok is false for a missing or unreadable
// value. A number too large to hold is the longest delay there is; a date in
// the past is no delay.
func parseRetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		switch {
		case secs < 0:
			return 0, false
		case secs > int64(math.MaxInt64/time.Second):
			return math.MaxInt64, true
		}
		return time.Duration(secs) * time.Second, true
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	return max(at.Sub(now), 0), true
}

// currentToken is the token to send: the one a 401 retry obtained, else the
// configured key.
func (c *Client) currentToken() string {
	c.tokenMu.RLock()
	token := c.token
	c.tokenMu.RUnlock()
	if token != "" {
		return token
	}
	return c.config.GetAPIKey()
}

// retryError carries the UnauthorizedRetry hook's error past the callers'
// transport-error wrapping, so the user reads it as the hook wrote it.
type retryError struct{ err error }

func (e *retryError) Error() string { return e.err.Error() }
func (e *retryError) Unwrap() error { return e.err }

// send executes the request build returns. When the answer is a 401 and the
// unauthorized hook supplies a different token, it builds and sends the
// request once more: build runs again so the retry carries its body afresh.
func (c *Client) send(ctx context.Context, method, reqURL string, build func() *resty.Request) (*resty.Response, error) {
	resp, err := build().SetContext(ctx).Execute(method, reqURL)
	if err != nil || c.onUnauthorized == nil || resp.StatusCode() != http.StatusUnauthorized {
		return resp, err
	}
	rejected := strings.TrimPrefix(resp.Request.Header.Get(authHeader), bearerPrefix)
	token, err := c.onUnauthorized(ctx, rejected)
	if err != nil {
		return nil, &retryError{err: err}
	}
	if token == "" || token == rejected {
		return resp, nil
	}
	c.tokenMu.Lock()
	c.token = token
	c.tokenMu.Unlock()
	return build().SetContext(ctx).Execute(method, reqURL)
}

// requestError wraps a failed send as an APIError, except the unauthorized
// hook's own error, which is returned as it is.
func requestError(op, message string, err error) error {
	var re *retryError
	if errors.As(err, &re) {
		return re.err
	}
	return &APIError{Op: op, Message: message, Err: err}
}

// Close releases resources held by the client
func (c *Client) Close() {
	_ = c.resty.Close()
}

// SendReport sends a report to the API and returns the launch the success
// body names, which is empty when the body names none.
func (c *Client) SendReport(ctx context.Context, report *domain.Launch) (ports.LaunchRef, error) {
	reqURL := c.endpoint + apiBasePath + "/collect"
	if c.config.IsVerbose() {
		fmt.Fprintf(os.Stderr, "POST %s\n", reqURL) // diagnostics on stderr (BUG-04)
	}
	// Idempotency-Key dedupes retries server-side: resty reuses this same request
	// across its retry attempts, so a 5xx/timeout that fires after the server
	// already committed won't create a duplicate launch (or double-count quota).
	// A 401 retry rebuilds the request with the same key.
	key := newIdempotencyKey()
	resp, err := c.send(ctx, http.MethodPost, reqURL, func() *resty.Request {
		req := c.resty.R().SetBody(report)
		if key != "" {
			req.SetHeader("Idempotency-Key", key)
		}
		return req
	})
	if err != nil {
		return ports.LaunchRef{}, requestError("send", "failed to send request", err)
	}

	if resp.IsStatusSuccess() {
		// The server can accept an upload and still say something was not kept
		// (for example files it did not store because storage is full). Show each
		// reason so the user is not left thinking everything arrived. This only
		// reads the body: whatever it holds, a success stays a success, so no
		// path here may return an error. Printed with or without --verbose.
		for _, reason := range parseCollectWarnings(resp.Bytes()) {
			fmt.Fprintf(c.warn, "warning: %s\n", reason)
		}
		return parseLaunch(resp.Bytes()), nil
	}

	return ports.LaunchRef{}, c.buildAPIError("send", resp)
}

// parseLaunch returns the launch a /collect success body names. What can't be read
// stays empty. Read apart from the warnings so a malformed seq does not hide them, and
// like them it never errors: the upload already succeeded.
func parseLaunch(body []byte) ports.LaunchRef {
	var seq struct {
		Seq int64 `json:"seq"`
	}
	if err := json.Unmarshal(body, &seq); err != nil || seq.Seq <= 0 {
		return ports.LaunchRef{}
	}
	var link struct {
		URL string `json:"url"`
	}
	// Apart from seq, so that a url of another type does not lose the launch number.
	if err := json.Unmarshal(body, &link); err != nil || !isWebURL(link.URL) {
		link.URL = ""
	}
	return ports.LaunchRef{Seq: seq.Seq, URL: link.URL}
}

// isWebURL reports whether s is an http(s) address that is safe to print on one line.
func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && !strings.ContainsFunc(s, unicode.IsSpace)
}

// parseCollectWarnings returns the reasons from the `warnings` list of a /collect
// success body, in order. It returns nil for anything it cannot read (an empty or
// non-JSON body, JSON that is not an object, a missing or malformed `warnings`
// key) and skips warnings with an empty reason, since there is nothing to print.
// Each reason is put on one line (see oneLine). It never errors: the upload
// already succeeded.
func parseCollectWarnings(body []byte) []string {
	var parsed struct {
		Warnings []struct {
			Reason string `json:"reason"`
		} `json:"warnings"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	var reasons []string
	for _, w := range parsed.Warnings {
		if w.Reason != "" {
			reasons = append(reasons, oneLine(w.Reason))
		}
	}
	return reasons
}

// oneLine replaces every control character in server text with a space. A
// reason or message from the server reaches stderr as it arrives, and one
// carrying a line break or an escape sequence could forge a second line in a CI
// log, one that looks like the CLI's own.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// uploadURLRequest is the body of the presign POST.
type uploadURLRequest struct {
	Filename string `json:"filename"`
	MimeType string `json:"mimeType"`
	FileSize int64  `json:"fileSize"`
}

// uploadURLResponse is the presign endpoint's success body.
type uploadURLResponse struct {
	UploadURL  string `json:"uploadUrl"`
	StorageKey string `json:"storageKey"`
}

// UploadVideo uploads one local video file via the presigned-URL flow
// (POST /api/v1/attachments/upload-url -> PUT bytes), mirroring the
// @qualflare/cypress and @qualflare/cucumberjs reporters' own
// video-uploader.ts, now that neither reporter performs uploads itself.
// Single attempt, no retry on the PUT (the presign request itself still
// goes through the client's normal retry policy via c.resty) — the caller
// (report_service.go) treats any error here as fail-open: log and skip,
// never fail the whole collect.
func (c *Client) UploadVideo(ctx context.Context, localPath, mimeType string) (string, int64, error) {
	// Read rather than stat-then-read: uploadBytes declares the size from the
	// bytes it actually has, so a separate stat would only add a window in which
	// the two could disagree.
	body, err := os.ReadFile(localPath) //nolint:gosec // path comes from a report this user just produced
	if err != nil {
		return "", 0, fmt.Errorf("read video file: %w", err)
	}
	return c.uploadBytes(ctx, body, mimeType, filepath.Base(localPath))
}

// UploadAttachment uploads one in-memory attachment (a screenshot decoded from a
// report's base64 `content`) through the same presigned-URL flow as UploadVideo.
//
// It exists because inlining is what makes /collect's 10MB body a shared budget
// between attachments and results — and since collect merges every shard into
// ONE request, enough shards exceed it with no single reporter having passed its
// own cap. Sending bytes out of band removes attachments from that budget
// entirely.
func (c *Client) UploadAttachment(ctx context.Context, data []byte, mimeType, filename string) (string, int64, error) {
	return c.uploadBytes(ctx, data, mimeType, filepath.Base(filename))
}

// uploadBytes is the presigned-URL flow both callers share: POST for a URL, then
// PUT the bytes straight to R2.
//
// The presign POST and the PUT share a generous, independent budget derived from
// ctx, not the raw ctx itself: command.go wraps the whole ProcessTestResults call
// in a single context.WithTimeout (the --timeout flag, else QF_TIMEOUT, else 120s)
// meant for lightweight metadata POSTs, and that same budget is otherwise
// shared with parsing, SendReport, this presign request AND the PUT — for
// anything but a tiny file, it is easily exhausted by network transfer alone.
// Deriving from ctx (rather than context.Background()) means a caller-supplied
// deadline tighter than 5 minutes still wins, since context.WithTimeout takes the
// earlier of the two deadlines.
func (c *Client) uploadBytes(ctx context.Context, body []byte, mimeType, filename string) (string, int64, error) {
	size := int64(len(body))

	uploadCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	reqURL := c.endpoint + apiBasePath + "/attachments/upload-url"
	var presign uploadURLResponse
	resp, err := c.send(uploadCtx, http.MethodPost, reqURL, func() *resty.Request {
		return c.resty.R().
			SetBody(uploadURLRequest{
				Filename: filename,
				MimeType: mimeType,
				FileSize: size,
			}).
			SetResult(&presign)
	})
	if err != nil {
		return "", 0, requestError("upload-url", "failed to request upload URL", err)
	}
	if !resp.IsStatusSuccess() {
		return "", 0, c.buildAPIError("upload-url", resp)
	}

	// The URL must be https (or plain http to a loopback host), and redirects
	// are not followed: the signed request and its bytes go only to the host
	// the presign answer named (CLI-005).
	if err := checkUploadURL(presign.UploadURL); err != nil {
		return "", 0, &APIError{Op: "upload-put", Message: "invalid upload URL", Err: err}
	}

	// A bare resty.New() client, not c.resty: the PUT target is R2, not the
	// Qualflare API, and must not carry the Authorization auth middleware that
	// c.resty's request middleware attaches to every request — the presigned
	// URL itself is the credential, matching the reporters' putObject, which
	// explicitly sends no auth header on the PUT.
	//
	// Assigned to a variable and closed explicitly (mirroring Client.Close's own
	// c.resty.Close()) rather than chained inline — an ad-hoc client that is never
	// closed leaks its connection pool on every upload.
	putClient := resty.New().SetRedirectPolicy(resty.RedirectNoPolicy())
	defer func() { _ = putClient.Close() }()

	putResp, err := putClient.R().
		SetContext(uploadCtx).
		SetHeader("Content-Type", mimeType).
		SetBody(body).
		Put(presign.UploadURL)
	if err != nil {
		// *url.Error's text carries the full presigned URL, signature
		// included. Keep only its inner error (still a net.Error for a
		// network failure or timeout, so the exit code stays 7).
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = fmt.Errorf("%s: %w", urlErr.Op, urlErr.Err)
		}
		return "", 0, &APIError{Op: "upload-put", Message: "failed to PUT bytes", Err: err}
	}
	if !putResp.IsStatusSuccess() {
		return "", 0, &APIError{Op: "upload-put", Message: fmt.Sprintf("PUT failed with status %d", putResp.StatusCode())}
	}

	return presign.StorageKey, size, nil
}

// checkUploadURL accepts an https URL, or a plain http one to a loopback host.
// Its errors never quote the URL: the query is the signature.
func checkUploadURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("cannot be parsed")
	}
	switch {
	case u.Scheme == "https" && u.Host != "":
		return nil
	case u.Scheme == "http" && isLoopbackHost(u.Hostname()):
		return nil
	}
	return fmt.Errorf("must be https, or http to a loopback host (got %s://%s)", u.Scheme, u.Hostname())
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// newIdempotencyKey returns a random RFC 4122 v4 UUID string (≤255 chars, the
// server's limit). One key is generated per collect invocation; resty reuses the
// underlying request across retries so the key stays stable, letting the server
// resolve a retried upload to the existing launch. Returns "" on the (practically
// impossible) RNG failure so the caller omits the header rather than failing.
func newIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10 (RFC 4122)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Get performs a GET request to the API. path must include the full API path (e.g. /api/v1/suites).
func (c *Client) Get(ctx context.Context, path string, params url.Values) (json.RawMessage, error) {
	reqURL := c.endpoint + path

	if c.config.IsVerbose() {
		display := reqURL
		if len(params) > 0 {
			display += "?" + params.Encode()
		}
		fmt.Fprintf(os.Stderr, "GET %s\n", display) // diagnostics on stderr (BUG-04)
	}

	resp, err := c.send(ctx, http.MethodGet, reqURL, func() *resty.Request {
		req := c.resty.R()
		if len(params) > 0 {
			req.SetQueryParamsFromValues(params)
		}
		return req
	})
	if err != nil {
		return nil, requestError("get", "failed to send request", err)
	}

	if resp.IsStatusSuccess() {
		body := resp.Bytes()
		if !json.Valid(body) {
			return nil, notJSONError("get", resp)
		}
		return body, nil
	}

	return nil, c.buildAPIError("get", resp)
}

// notJSONQuoteRunes is how much of a body that is not JSON the error quotes,
// and notJSONTypeRunes how much of its content type: enough to recognise a
// captive portal or a proxy page, short enough for one line of stderr.
const (
	notJSONQuoteRunes = 120
	notJSONTypeRunes  = 40
)

// notJSONError is the error for a 2xx answer that is empty or not valid JSON:
// a captive portal, a proxy's login page or a body cut short. It names the
// content type and quotes the start of the body on one line (CLI-015).
func notJSONError(op string, resp *resty.Response) *APIError {
	contentType := clipRunes(strings.TrimSpace(oneLine(resp.Header().Get("Content-Type"))), notJSONTypeRunes)
	if contentType == "" {
		contentType = "no content type"
	}
	quote := clipRunes(strings.TrimSpace(oneLine(string(resp.Bytes()))), notJSONQuoteRunes)
	if quote == "" {
		quote = "(empty body)"
	}
	return &APIError{
		Op:         op,
		Code:       CodeNotJSON,
		StatusCode: resp.StatusCode(),
		Message:    fmt.Sprintf("expected JSON but got %s: %s", contentType, quote),
	}
}

// clipRunes cuts s to at most n runes, marking a cut with "...".
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// redactDebugLog strips the API token from a --debug log entry before resty
// formats it. resty invokes this callback BEFORE the formatter, on a copy of
// the headers, so the mutation takes effect without touching the request and
// the credential never reaches stderr (OBS-06).
//
// It also hides the presign answer's uploadUrl: the signed URL is itself a
// credential for the storage bucket (CLI-005).
func redactDebugLog(dl *resty.DebugLog) {
	if dl == nil {
		return
	}
	if dl.Response != nil {
		dl.Response.Body = uploadURLField.ReplaceAllString(dl.Response.Body, `"uploadUrl":"***REDACTED***"`)
	}
	if dl.Request == nil || dl.Request.Header == nil {
		return
	}
	if dl.Request.Header.Get(authHeader) != "" {
		dl.Request.Header.Set(authHeader, bearerPrefix+"***REDACTED***")
	}
}

// uploadURLField matches the uploadUrl member of a JSON body, value included.
var uploadURLField = regexp.MustCompile(`"uploadUrl"\s*:\s*"[^"]*"`)

// buildAPIError creates an APIError from a non-success response
func (c *Client) buildAPIError(op string, resp *resty.Response) *APIError {
	apiErr := &APIError{
		Op:         op,
		StatusCode: resp.StatusCode(),
	}

	var errResp ErrorResponse
	if err := json.Unmarshal(resp.Bytes(), &errResp); err == nil {
		apiErr.Code = errResp.Code
		apiErr.RequestID = errResp.RequestID
		apiErr.Message = resolveErrorMessage(errResp, resp.StatusCode())
	} else {
		apiErr.Message = genericStatusMessage(resp.StatusCode())
	}
	apiErr.GenericMessage = apiErr.Message == genericStatusMessage(resp.StatusCode())
	if apiErr.StatusCode == http.StatusUnauthorized && c.loginHint != nil {
		apiErr.LoginHint = c.loginHint()
	}

	return apiErr
}

// resolveErrorMessage picks the message to show the user. It prefers the server's
// own message (the enriched envelope is client-safe for 4xx), falling back to a
// CLI-specific friendly hint only when the server gave no message (SYNC-01/10).
// The previous order let a hardcoded friendly string override the server — and
// mapped the GENERIC 404 code common.resource_not_found to "Language not found",
// so a missing cluster or suite rendered as a BCP-47 language error.
func resolveErrorMessage(errResp ErrorResponse, statusCode int) string {
	switch {
	case errResp.Message != "":
		return errResp.Message
	case getUserFriendlyMessage(errResp.Code) != "":
		return getUserFriendlyMessage(errResp.Code)
	case errResp.Error != "":
		return errResp.Error
	default:
		return genericStatusMessage(statusCode)
	}
}

// genericStatusMessage is the message used when the server sent none.
func genericStatusMessage(statusCode int) string {
	return fmt.Sprintf("API request failed with status %d", statusCode)
}

// APIError represents an API error
type APIError struct {
	Op         string
	Message    string
	Code       string
	StatusCode int
	RequestID  string
	Err        error

	// GenericMessage is true when the server sent no message, so Message is
	// the "API request failed with status N" fallback.
	GenericMessage bool
	// LoginHint is the next step a 401 shows (WithLoginHint); empty means the
	// generic one.
	LoginHint string
}

// actionHint returns a short next step for the failure so the error is
// fixable, not just descriptive (OBS-05, CLI-003).
func (e *APIError) actionHint() string {
	switch {
	case e.StatusCode == http.StatusUnauthorized:
		if e.LoginHint != "" {
			return " — " + e.LoginHint
		}
		return " — sign in again with 'qf login <identifier>'"
	case e.StatusCode == http.StatusForbidden:
		// A 403 has several causes (a token for another project, a role
		// without the permission, a revoked membership). The server's own
		// message says which; with none, stay neutral.
		if e.GenericMessage {
			return " — access denied for this token or project"
		}
		return ""
	case e.StatusCode == http.StatusTooManyRequests:
		return " — rate limited; wait a moment and retry"
	case e.StatusCode >= 500:
		return " — temporary server problem; retry later"
	case e.StatusCode == http.StatusPaymentRequired:
		// The server's message for these two refusals already says what to do
		// (remove members, delete old runs, upgrade), so the generic hint would
		// only dilute it. Every other 402, including one from an older server
		// that sends no code, keeps the hint.
		if e.Code == ports.CodeWorkspaceFrozen || e.Code == ports.CodeStorageExceeded {
			return ""
		}
		return " — a plan limit was reached; check your Qualflare subscription"
	}
	return ""
}

func (e *APIError) Error() string {
	// Surface the server's request_id so a user can quote it to support (OBS-01).
	suffix := e.actionHint()
	if e.RequestID != "" {
		suffix += fmt.Sprintf(" [request_id: %s]", e.RequestID)
	}
	if e.StatusCode > 0 {
		// The fallback message already names the status.
		if e.Message == genericStatusMessage(e.StatusCode) {
			return fmt.Sprintf("%s: %s%s", e.Op, e.Message, suffix)
		}
		return fmt.Sprintf("%s: %s (status: %d)%s", e.Op, e.Message, e.StatusCode, suffix)
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v%s", e.Op, e.Message, e.Err, suffix)
	}
	return fmt.Sprintf("%s: %s%s", e.Op, e.Message, suffix)
}

// ErrorCode and ErrorMessage make *APIError a ports.CodedError, so callers
// outside this adapter can see why a request was refused without importing it.
func (e *APIError) ErrorCode() string { return e.Code }

// ErrorMessage is the server's message on one line (see oneLine), since callers
// print it as it is. Error() is not changed.
func (e *APIError) ErrorMessage() string { return oneLine(e.Message) }

// PlanLimitReason makes *APIError a ports.PlanLimitRefusal. Both the status and
// the code have to match: the server also sends quota.exceeded with a 400 for
// limits that are not about the plan, and a 402 can mean a frozen workspace, a
// full storage or a lapsed subscription. The request id stays with the reason so
// the refusal can still be quoted to support.
func (e *APIError) PlanLimitReason() (string, bool) {
	if e.StatusCode != http.StatusPaymentRequired || e.Code != ports.CodeQuotaExceeded {
		return "", false
	}
	reason := e.ErrorMessage()
	if e.RequestID != "" {
		reason += " [request_id: " + oneLine(e.RequestID) + "]"
	}
	return reason, true
}

func (e *APIError) Unwrap() error {
	return e.Err
}

// ErrorResponse mirrors the server's enriched error envelope
// {code, message?, request_id?, fields?}. `error` is legacy/back-compat.
type ErrorResponse struct {
	Error     string `json:"error"`
	Message   string `json:"message"`
	Code      string `json:"code"`
	RequestID string `json:"request_id"`
}

// API error codes — must match server's result.Code constants (dot-notation).
// NOTE: common.resource_not_found is the GENERIC 404 and must NOT be aliased to a
// specific resource — doing so rendered every 404 as "Language not found" (SYNC-10).
const (
	ErrCodeEnvironmentNotFound = "environment.not_found"
	ErrCodeMilestoneNotFound   = "milestone.not_found"
	ErrCodeValidationFailed    = "common.validation_failed"
	ErrCodeRateLimited         = "common.rate_limited"
)

// CodeNotJSON is the APIError code, set by the CLI rather than the server, for a
// 2xx answer that is empty or not JSON. The CLI exits 7 for it.
const CodeNotJSON = "response.not_json"

// getUserFriendlyMessage returns a CLI-specific hint for a few known codes. It is
// only used as a fallback when the server sent no message (see buildAPIError).
func getUserFriendlyMessage(code string) string {
	switch code {
	case ErrCodeEnvironmentNotFound:
		return "Environment not found. Please check the environment name or create it in Qualflare."
	case ErrCodeMilestoneNotFound:
		return "Milestone not found. Please check the milestone sequence number or create it in Qualflare."
	case ErrCodeValidationFailed:
		return "Validation failed. Please check your request data."
	case ErrCodeRateLimited:
		return "Too many requests."
	default:
		return ""
	}
}
