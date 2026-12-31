package http

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/core/ports"
)

// stubConfig is a ports.ConfigProvider that keeps the client pointed at an httptest
// server. Retries are off by default so a test asserting on a 5xx doesn't wait for the
// real backoff schedule; retryMax is opened up only by the retry test itself.
type stubConfig struct {
	endpoint string
	apiKey   string
	debug    bool
	verbose  bool
	retryMax int
	maxDelay time.Duration // 0 means 2ms
	timeout  time.Duration // 0 means 5s
}

func (c *stubConfig) GetAPIKey() string                   { return c.apiKey }
func (c *stubConfig) GetAPIEndpoint() string              { return c.endpoint }
func (c *stubConfig) GetEnvironment() string              { return "test" }
func (c *stubConfig) SetEnvironmentFallback(string)       {}
func (c *stubConfig) IsArtifactUploadEnabled(string) bool { return false }
func (c *stubConfig) GetLanguage() string                 { return "en-US" }
func (c *stubConfig) GetPlatform() string                 { return "linux" }
func (c *stubConfig) SetPlatformFallback(string) bool     { return false }
func (c *stubConfig) GetMilestone() int64                 { return 0 }
func (c *stubConfig) GetMaxFileSize() int64               { return 1 << 20 }
func (c *stubConfig) GetCLIVersion() string               { return "test" }
func (c *stubConfig) GetBranch() string                   { return "main" }
func (c *stubConfig) GetCommit() string                   { return "abc123" }
func (c *stubConfig) GetCommitMessage() string            { return "" }
func (c *stubConfig) GetCIRun() domain.CIRun              { return domain.CIRun{} }
func (c *stubConfig) GetRetryConfig() (int, time.Duration, time.Duration) {
	maxDelay := c.maxDelay
	if maxDelay == 0 {
		maxDelay = 2 * time.Millisecond
	}
	return c.retryMax, time.Millisecond, maxDelay
}
func (c *stubConfig) GetTimeout() time.Duration {
	if c.timeout > 0 {
		return c.timeout
	}
	return 5 * time.Second
}
func (c *stubConfig) IsVerbose() bool         { return c.verbose }
func (c *stubConfig) IsQuiet() bool           { return false }
func (c *stubConfig) IsDryRun() bool          { return false }
func (c *stubConfig) IsDebug() bool           { return c.debug }
func (c *stubConfig) IsNoCaptureOutput() bool { return false }
func (c *stubConfig) IsShard() bool           { return false }
func (c *stubConfig) GetArtifactsDir() string { return "" }
func (c *stubConfig) AllowEmpty() bool        { return false }
func (c *stubConfig) Validate() error         { return nil }

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewHTTPClient(&stubConfig{endpoint: srv.URL, apiKey: "qf_secret"})
	t.Cleanup(c.Close)
	return c
}

// TestNewHTTPClient_TrimsEndpointSlash: the endpoint is concatenated with a leading-slash
// path, so a configured trailing slash would produce `//api/v1/collect`.
func TestNewHTTPClient_TrimsEndpointSlash(t *testing.T) {
	c := NewHTTPClient(&stubConfig{endpoint: "https://api.example.com/"})
	defer c.Close()
	if c.endpoint != "https://api.example.com" {
		t.Errorf("endpoint = %q, want the trailing slash trimmed", c.endpoint)
	}
}

func TestNewHTTPClient_AppliesOptions(t *testing.T) {
	called := false
	c := NewHTTPClient(&stubConfig{endpoint: "https://x"}, func(cl *Client) { called = true })
	defer c.Close()
	if !called {
		t.Error("ClientOption was not applied")
	}
}

// TestSendReport_Success also pins the two headers the upload contract depends on: the
// auth token (CLI-H2), sent as "Authorization: Bearer" and never as the legacy
// QF_TOKEN header, and a stable Idempotency-Key, without which a retried 5xx could
// double-create a launch.
func TestSendReport_Success(t *testing.T) {
	var gotAuth, gotLegacy, gotKey, gotPath string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotLegacy = r.Header.Get("QF_TOKEN")
		gotKey = r.Header.Get("Idempotency-Key")
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	})

	if _, err := c.SendReport(context.Background(), &domain.Launch{}); err != nil {
		t.Fatalf("SendReport() = %v, want nil", err)
	}
	if gotPath != apiBasePath+"/collect" {
		t.Errorf("path = %q, want %q", gotPath, apiBasePath+"/collect")
	}
	if gotAuth != "Bearer qf_secret" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer qf_secret")
	}
	if gotLegacy != "" {
		t.Errorf("QF_TOKEN header = %q, want none", gotLegacy)
	}
	if gotKey == "" {
		t.Error("Idempotency-Key header was not sent")
	}
}

// TestSendReport_ReturnsLaunch: the launch number and its link come from the 201 body. A body
// without them, or with a link that isn't one, is still a success.
func TestSendReport_ReturnsLaunch(t *testing.T) {
	const link = "https://app.example.com/project/acme/launches?p=launch&p.seq=42"
	for _, tc := range []struct {
		name string
		body string
		want ports.LaunchRef
	}{
		{"seq and url", `{"seq":42,"url":"` + link + `"}`, ports.LaunchRef{Seq: 42, URL: link}},
		{"an older server sends no url", `{"seq":42}`, ports.LaunchRef{Seq: 42}},
		{"no seq in the body", `{"warnings":[]}`, ports.LaunchRef{}},
		{"empty body", ``, ports.LaunchRef{}},
		{"a url of another type", `{"seq":42,"url":7}`, ports.LaunchRef{Seq: 42}},
		{"not a web address", `{"seq":42,"url":"javascript:alert(1)"}`, ports.LaunchRef{Seq: 42}},
		{"a line break in the url", `{"seq":42,"url":"https://a.example/\n::error::x"}`, ports.LaunchRef{Seq: 42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(tc.body))
			})
			got, err := c.SendReport(context.Background(), &domain.Launch{})
			if err != nil {
				t.Fatalf("SendReport() error = %v, want nil", err)
			}
			if got != tc.want {
				t.Errorf("SendReport() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSendReport_APIError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"auth.invalid_token","message":"token expired","request_id":"req-7"}`))
	})

	_, err := c.SendReport(context.Background(), &domain.Launch{})
	if err == nil {
		t.Fatal("SendReport() = nil, want an error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error is %T, want *APIError", err)
	}
	if apiErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("StatusCode = %d, want 401", apiErr.StatusCode)
	}
	if apiErr.Op != "send" || apiErr.Code != "auth.invalid_token" || apiErr.RequestID != "req-7" {
		t.Errorf("got op=%q code=%q requestID=%q", apiErr.Op, apiErr.Code, apiErr.RequestID)
	}
	// The server's own message wins over any hardcoded friendly string (SYNC-01/10).
	if apiErr.Message != "token expired" {
		t.Errorf("Message = %q, want the server's message", apiErr.Message)
	}
}

func TestSendReport_402CarriesCode(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"code":"billing.workspace_frozen","message":"m"}`))
	})

	_, err := c.SendReport(context.Background(), &domain.Launch{})
	var coded ports.CodedError
	if !errors.As(err, &coded) {
		t.Fatalf("error %v (%T) does not implement ports.CodedError", err, err)
	}
	if coded.ErrorCode() != ports.CodeWorkspaceFrozen {
		t.Errorf("ErrorCode() = %q, want %q", coded.ErrorCode(), ports.CodeWorkspaceFrozen)
	}
	if coded.ErrorMessage() != "m" {
		t.Errorf("ErrorMessage() = %q, want the server's message alone", coded.ErrorMessage())
	}
}

// The server's message reaches stderr as it arrives; a line break or an escape
// sequence in it could forge a second line in a CI log. ErrorMessage puts it on
// one line; Error() keeps the message as sent.
func TestAPIError_ErrorMessageIsOneLine(t *testing.T) {
	e := &APIError{Op: "send", Message: "a\r\nb", Code: ports.CodeStorageExceeded, StatusCode: http.StatusPaymentRequired}
	if got := e.ErrorMessage(); got != "a  b" {
		t.Errorf("ErrorMessage() = %q, want %q", got, "a  b")
	}
	if !strings.Contains(e.Error(), "a\r\nb") {
		t.Errorf("Error() = %q, want the message unchanged", e.Error())
	}
}

func TestSendReport_TransportError(t *testing.T) {
	c := NewHTTPClient(&stubConfig{endpoint: "http://127.0.0.1:1"})
	defer c.Close()

	_, err := c.SendReport(context.Background(), &domain.Launch{})
	if err == nil {
		t.Fatal("SendReport() = nil, want a transport error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error is %T, want *APIError", err)
	}
	// StatusCode stays 0 for a transport failure, and the cause must be unwrappable.
	if apiErr.StatusCode != 0 || apiErr.Unwrap() == nil {
		t.Errorf("StatusCode = %d, Unwrap() = %v; want 0 and a non-nil cause", apiErr.StatusCode, apiErr.Unwrap())
	}
}

// TestSendReport_DoesNotFollowRedirects guards the token leak in NewHTTPClient's comment:
// the auth middleware re-runs on every hop, so following a cross-host redirect would
// forward the token to that host.
func TestSendReport_DoesNotFollowRedirects(t *testing.T) {
	var elsewhereHit bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhereHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer elsewhere.Close()

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/steal", http.StatusTemporaryRedirect)
	})

	if _, err := c.SendReport(context.Background(), &domain.Launch{}); err == nil {
		t.Error("SendReport() = nil; a redirect must not be followed silently")
	}
	if elsewhereHit {
		t.Error("the redirect target was contacted — the token could leak to another host")
	}
}

// TestSendReport_RetriesTransientStatus covers CLI-H2: resty v3 refuses to retry POST
// unless non-idempotent retry is enabled, which would leave the retry policy dead for
// the CLI's primary job.
func TestSendReport_RetriesTransientStatus(t *testing.T) {
	var attempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewHTTPClient(&stubConfig{endpoint: srv.URL, retryMax: 2})
	defer c.Close()

	if _, err := c.SendReport(context.Background(), &domain.Launch{}); err != nil {
		t.Fatalf("SendReport() = %v, want the retry to succeed", err)
	}
	if attempts < 2 {
		t.Errorf("attempts = %d, want the 503 to be retried", attempts)
	}
}

func TestGet_SuccessWithParams(t *testing.T) {
	var gotQuery url.Values
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte(`{"items":[1,2]}`))
	})

	raw, err := c.Get(context.Background(), "/api/v1/suites", url.Values{"limit": {"10"}})
	if err != nil {
		t.Fatalf("Get() = %v, want nil", err)
	}
	var body struct {
		Items []int `json:"items"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("response is not the raw JSON body: %v", err)
	}
	if len(body.Items) != 2 {
		t.Errorf("items = %v, want 2 entries", body.Items)
	}
	if gotQuery.Get("limit") != "10" {
		t.Errorf("query limit = %q, want %q", gotQuery.Get("limit"), "10")
	}
}

// The caller's context owns the deadline (CLI-001): the client has no timeout of
// its own, so a config timeout shorter than the request takes cannot cut it off.
// Every caller passes a context with a deadline (fetchAndPrint, runCollect,
// uploadBytes), and that deadline is the one that governs.
func TestClient_NoClientLevelTimeoutCapsContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	c := NewHTTPClient(&stubConfig{endpoint: srv.URL, apiKey: "qfp_secret", timeout: 50 * time.Millisecond})
	t.Cleanup(c.Close)

	t.Run("context with a longer deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := c.Get(ctx, "/api/v1/suites", nil); err != nil {
			t.Fatalf("Get() = %v, want nil: the 2s context deadline, not the 50ms config timeout, governs", err)
		}
	})

	// resty applies a client-level timeout only to a context without a deadline,
	// so this case is the one that shows no such timeout is set.
	t.Run("context without a deadline", func(t *testing.T) {
		if _, err := c.Get(context.Background(), "/api/v1/suites", nil); err != nil {
			t.Fatalf("Get() = %v, want nil: the client must not add the 50ms config timeout", err)
		}
	})
}

func TestGet_APIErrorWithoutJSONBody(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("<html>gateway exploded</html>"))
	})

	_, err := c.Get(context.Background(), "/api/v1/suites", nil)
	if err == nil {
		t.Fatal("Get() = nil, want an error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error is %T, want *APIError", err)
	}
	if apiErr.Op != "get" {
		t.Errorf("Op = %q, want %q", apiErr.Op, "get")
	}
	// A non-JSON body must still produce a usable message rather than an empty one.
	if !strings.Contains(apiErr.Message, "500") {
		t.Errorf("Message = %q, want it to mention the status", apiErr.Message)
	}
}

func TestGet_ContextCancelled(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := c.Get(ctx, "/api/v1/suites", nil); err == nil {
		t.Error("Get() with a cancelled context = nil, want an error")
	}
}

// TestNewIdempotencyKey checks the RFC 4122 v4 shape the server validates against, and
// that keys differ between invocations — a constant key would collapse separate uploads
// into one launch server-side.
func TestNewIdempotencyKey(t *testing.T) {
	uuidV4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	seen := make(map[string]bool, 100)
	for range 100 {
		key := newIdempotencyKey()
		if !uuidV4.MatchString(key) {
			t.Fatalf("newIdempotencyKey() = %q, want an RFC 4122 v4 UUID", key)
		}
		if seen[key] {
			t.Fatalf("newIdempotencyKey() repeated %q", key)
		}
		seen[key] = true
	}
}

func TestAPIError_Error(t *testing.T) {
	tests := []struct {
		name  string
		err   *APIError
		wants []string
	}{
		{
			"status and request id",
			&APIError{Op: "send", Message: "nope", StatusCode: 401, RequestID: "req-1"},
			[]string{"send: nope", "status: 401", "sign in again with 'qf login <identifier>'", "request_id: req-1"},
		},
		{
			"forbidden hint when the server sent no message",
			&APIError{Op: "get", Message: "API request failed with status 403", StatusCode: 403, GenericMessage: true},
			[]string{"get: API request failed with status 403", "access denied for this token or project"},
		},
		{
			"payment hint",
			&APIError{Op: "send", Message: "limit", StatusCode: 402},
			[]string{"plan limit"},
		},
		{
			"wrapped transport error",
			&APIError{Op: "send", Message: "failed to send request", Err: errors.New("dial tcp")},
			[]string{"send: failed to send request", "dial tcp"},
		},
		{
			"bare message",
			&APIError{Op: "send", Message: "something"},
			[]string{"send: something"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.err.Error()
			for _, want := range tt.wants {
				if !strings.Contains(got, want) {
					t.Errorf("Error() = %q, missing %q", got, want)
				}
			}
		})
	}
}

const (
	frozenMessage  = "This workspace is larger than its plan allows (4 of 3 members, 2 of 2 projects), so nothing new can be created. Remove members or projects until it fits, or upgrade the plan."
	storageMessage = "Storage is full (1.2 GB of 1.0 GB). Results are still saved, but new files are not. Delete old runs, wait for run files older than 30 days to expire, or upgrade the plan."
)

const genericPlanHint = "a plan limit was reached"

// assertNoHintKeepsRest checks that a self-explaining 402 drops only the generic
// hint: the status and the request id suffix stay.
func assertNoHintKeepsRest(t *testing.T, code, message, mustContain string) {
	t.Helper()
	e := &APIError{Op: "send", Message: message, StatusCode: 402, Code: code}
	got := e.Error()
	if !strings.Contains(got, mustContain) {
		t.Errorf("Error() = %q, missing %q", got, mustContain)
	}
	if strings.Contains(got, genericPlanHint) {
		t.Errorf("Error() = %q, must not carry the generic plan-limit hint", got)
	}
	if !strings.HasSuffix(got, "(status: 402)") {
		t.Errorf("Error() = %q, want it to end with (status: 402)", got)
	}
	e.RequestID = "abc"
	if got := e.Error(); !strings.HasSuffix(got, "(status: 402) [request_id: abc]") {
		t.Errorf("Error() = %q, want the request id appended after the status", got)
	}
}

func TestAPIError_Error_FrozenWorkspaceHasNoGenericHint(t *testing.T) {
	assertNoHintKeepsRest(t, "billing.workspace_frozen", frozenMessage, "4 of 3 members")
}

func TestAPIError_Error_StorageFullHasNoGenericHint(t *testing.T) {
	assertNoHintKeepsRest(t, "quota.storage_exceeded", storageMessage, "1.2 GB of 1.0 GB")
}

func TestAPIError_Error_OtherPlanLimitKeepsHint(t *testing.T) {
	// An older server sends no code at all; it keeps the hint too.
	for _, code := range []string{"quota.exceeded", ""} {
		e := &APIError{Op: "send", Message: "limit", StatusCode: 402, Code: code}
		if got := e.Error(); !strings.Contains(got, genericPlanHint) {
			t.Errorf("code %q: Error() = %q, missing %q", code, got, genericPlanHint)
		}
	}
}

func TestAPIError_Unwrap(t *testing.T) {
	cause := errors.New("root cause")
	if got := (&APIError{Err: cause}).Unwrap(); !errors.Is(got, cause) {
		t.Errorf("Unwrap() = %v, want the wrapped cause", got)
	}
	if got := (&APIError{}).Unwrap(); got != nil {
		t.Errorf("Unwrap() with no cause = %v, want nil", got)
	}
}

// TestClient_RetryAfterCap (CLI-002): a Retry-After longer than the client's
// maximum retry delay fails fast with one request instead of sleeping; a short,
// missing or unreadable one keeps the normal retries.
func TestClient_RetryAfterCap(t *testing.T) {
	cases := []struct {
		name       string
		retryAfter string
		wantCalls  int
	}{
		{"seconds above the cap", "1", 1},
		{"zero seconds", "0", 4},
		{"no header", "", 4},
		{"HTTP date an hour ahead", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat), 1},
		{"unreadable", "banana", 4},
		{"too large to hold", "99999999999", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer srv.Close()
			c := NewHTTPClient(&stubConfig{endpoint: srv.URL, retryMax: 3, maxDelay: 200 * time.Millisecond})
			defer c.Close()

			start := time.Now()
			_, err := c.Get(context.Background(), "/api/v1/suites", nil)
			elapsed := time.Since(start)

			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("Get() error = %v, want a 429 APIError (exit 7)", err)
			}
			if got := int(calls.Load()); got != tc.wantCalls {
				t.Errorf("requests = %d, want %d", got, tc.wantCalls)
			}
			if tc.wantCalls == 1 && elapsed >= 500*time.Millisecond {
				t.Errorf("took %v, want a fail-fast answer under 500ms", elapsed)
			}
		})
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		in     string
		want   time.Duration
		wantOK bool
	}{
		{"", 0, false},
		{"banana", 0, false},
		{"-5", 0, false},
		{" 2 ", 2 * time.Second, true},
		{"99999999999", math.MaxInt64, true},
		{"999999999999999999999999", math.MaxInt64, true},
		{now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second, true},
		{now.Add(-time.Hour).Format(http.TimeFormat), 0, true},
	}
	for _, tc := range cases {
		got, ok := parseRetryAfter(tc.in, now)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("parseRetryAfter(%q) = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.wantOK)
		}
	}
}

// getNotJSON answers every GET with a 200 carrying contentType and body, and
// returns what Get gives back.
func getNotJSON(t *testing.T, contentType, body string) (json.RawMessage, error) {
	t.Helper()
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	})
	return c.Get(context.Background(), "/api/v1/suites", nil)
}

// wantNotJSON asserts err is the APIError a 2xx answer that is not JSON gives:
// code response.not_json, status 200, op get (CLI-015).
func wantNotJSON(t *testing.T, raw json.RawMessage, err error) *APIError {
	t.Helper()
	if raw != nil {
		t.Errorf("Get() returned a %d-byte body, want nil", len(raw))
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("Get() error = %v, want an *APIError", err)
	}
	if apiErr.Code != CodeNotJSON || apiErr.StatusCode != http.StatusOK || apiErr.Op != "get" {
		t.Errorf("APIError = {Op:%q Code:%q StatusCode:%d}, want {get %s 200}",
			apiErr.Op, apiErr.Code, apiErr.StatusCode, CodeNotJSON)
	}
	return apiErr
}

// A captive portal answers 200 with an HTML page. It is an error that names
// what came back, not data printed as if it were the API's answer (CLI-015).
func TestGet_HTMLBodyIsError(t *testing.T) {
	raw, err := getNotJSON(t, "text/html", "<html>captive portal</html>")
	apiErr := wantNotJSON(t, raw, err)
	for _, want := range []string{"expected JSON", "text/html", "captive portal"} {
		if !strings.Contains(apiErr.Message, want) {
			t.Errorf("Message = %q, want it to contain %q", apiErr.Message, want)
		}
	}
}

func TestGet_EmptyBodyIsError(t *testing.T) {
	raw, err := getNotJSON(t, "", "")
	apiErr := wantNotJSON(t, raw, err)
	if !strings.Contains(apiErr.Message, "expected JSON") {
		t.Errorf("Message = %q, want it to contain %q", apiErr.Message, "expected JSON")
	}
}

func TestGet_TruncatedJSONIsError(t *testing.T) {
	raw, err := getNotJSON(t, "application/json", `{"items":[`)
	apiErr := wantNotJSON(t, raw, err)
	if !strings.Contains(apiErr.Message, "application/json") {
		t.Errorf("Message = %q, want it to name the content type", apiErr.Message)
	}
}

func TestGet_ValidJSONUnchanged(t *testing.T) {
	raw, err := getNotJSON(t, "application/json", `{"items":[]}`)
	if err != nil {
		t.Fatalf("Get() = %v, want nil", err)
	}
	if string(raw) != `{"items":[]}` {
		t.Errorf("Get() body = %q, want the raw body", raw)
	}
}

// The body quoted in the message is one line and clipped, so a large page
// cannot flood stderr or forge a line of its own.
func TestGet_NotJSONMessageIsOneLineAndClipped(t *testing.T) {
	body := strings.Repeat("<p>portal\nline</p>\r\n", 10*1024/20)
	raw, err := getNotJSON(t, "text/plain", body)
	apiErr := wantNotJSON(t, raw, err)
	for _, msg := range []string{apiErr.Message, apiErr.Error()} {
		if len(msg) > 200 {
			t.Errorf("message is %d bytes, want <= 200: %q", len(msg), msg)
		}
		if strings.ContainsAny(msg, "\r\n") {
			t.Errorf("message spans lines: %q", msg)
		}
	}
	if !strings.Contains(apiErr.Message, "portal") {
		t.Errorf("Message = %q, want the start of the body", apiErr.Message)
	}
}
