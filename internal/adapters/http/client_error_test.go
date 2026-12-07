package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestActionHint (OBS-05) asserts common auth/authz failures carry an actionable
// next step, not just a description.
func TestActionHint(t *testing.T) {
	if got := (&APIError{StatusCode: 401, Message: "invalid token"}).Error(); !strings.Contains(got, "qf login") {
		t.Fatalf("401 should hint `qf login`: %q", got)
	}
	if got := (&APIError{StatusCode: 403, Message: "API request failed with status 403", GenericMessage: true}).Error(); !strings.Contains(got, "access denied") {
		t.Fatalf("403 with no server message should hint about access: %q", got)
	}
	if got := (&APIError{StatusCode: 500, Message: "boom"}).Error(); strings.Contains(got, "qf login") {
		t.Fatalf("500 must not carry an auth hint: %q", got)
	}
}

// TestPlanLimitReason pins what counts as a plan-limit refusal: the 402 with the
// code quota.exceeded, and nothing that merely shares one of the two. The server
// also sends quota.exceeded with a 400 for limits that are not about the plan.
func TestPlanLimitReason(t *testing.T) {
	cases := []struct {
		name string
		err  APIError
		want string
		ok   bool
	}{
		{
			name: "402 quota.exceeded",
			err:  APIError{StatusCode: 402, Code: "quota.exceeded", Message: "Launches quota exceeded (100/100)"},
			want: "Launches quota exceeded (100/100)",
			ok:   true,
		},
		{
			name: "the request id is kept for support",
			err:  APIError{StatusCode: 402, Code: "quota.exceeded", Message: "limit", RequestID: "req-1"},
			want: "limit [request_id: req-1]",
			ok:   true,
		},
		{
			name: "server text cannot forge a log line",
			err:  APIError{StatusCode: 402, Code: "quota.exceeded", Message: "limit\nOK done", RequestID: "req\n1"},
			want: "limit OK done [request_id: req 1]",
			ok:   true,
		},
		{name: "frozen workspace", err: APIError{StatusCode: 402, Code: "billing.workspace_frozen", Message: "x"}},
		{name: "storage full", err: APIError{StatusCode: 402, Code: "quota.storage_exceeded", Message: "x"}},
		{name: "402 without a code", err: APIError{StatusCode: 402, Message: "x"}},
		{name: "400 with the code", err: APIError{StatusCode: 400, Code: "quota.exceeded", Message: "x"}},
		{name: "403 with the code", err: APIError{StatusCode: 403, Code: "quota.exceeded", Message: "x"}},
		{name: "no response at all", err: APIError{Code: "quota.exceeded", Message: "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.err.PlanLimitReason()
			if got != tc.want || ok != tc.ok {
				t.Fatalf("PlanLimitReason() = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestResolveErrorMessage (SYNC-01/10) pins the error-message selection: the
// server's message wins, and the generic 404 code common.resource_not_found no
// longer renders as "Language not found".
func TestResolveErrorMessage(t *testing.T) {
	cases := []struct {
		name string
		resp ErrorResponse
		code int
		want string
	}{
		{
			name: "generic 404 uses server message, not a language error",
			resp: ErrorResponse{Code: "common.resource_not_found", Message: "cluster not found"},
			code: 404,
			want: "cluster not found",
		},
		{
			name: "generic 404 with no message falls back to a generic status line",
			resp: ErrorResponse{Code: "common.resource_not_found"},
			code: 404,
			want: "API request failed with status 404",
		},
		{
			name: "server message always preferred over the friendly hint",
			resp: ErrorResponse{Code: "environment.not_found", Message: "environment 'prod' not found"},
			code: 404,
			want: "environment 'prod' not found",
		},
		{
			name: "friendly hint used only when the server sent no message",
			resp: ErrorResponse{Code: "environment.not_found"},
			code: 404,
			want: getUserFriendlyMessage("environment.not_found"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveErrorMessage(tc.resp, tc.code); got != tc.want {
				t.Fatalf("resolveErrorMessage = %q, want %q", got, tc.want)
			}
		})
	}
}

// getError answers every request with status and body and returns the *APIError
// a Get against it gives.
func getError(t *testing.T, status int, body string, opts ...ClientOption) *APIError {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c := NewHTTPClient(&stubConfig{endpoint: srv.URL, apiKey: "qfp_secret"}, opts...)
	t.Cleanup(c.Close)
	_, err := c.Get(context.Background(), "/api/v1/suites", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("Get() error = %v, want an *APIError", err)
	}
	return apiErr
}

// TestAPIError_GenericMessageDropsDuplicateStatus (CLI-003): the fallback
// message already names the status, so Error() does not repeat it; a message
// from the server keeps it.
func TestAPIError_GenericMessageDropsDuplicateStatus(t *testing.T) {
	apiErr := getError(t, http.StatusTooManyRequests, "")
	if !apiErr.GenericMessage {
		t.Errorf("GenericMessage = false, want true for a body with no message")
	}
	want := "get: API request failed with status 429 — rate limited; wait a moment and retry"
	if got := apiErr.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}

	withMessage := getError(t, http.StatusTooManyRequests, `{"message":"slow down"}`)
	if withMessage.GenericMessage {
		t.Errorf("GenericMessage = true, want false when the server sent a message")
	}
	if got := withMessage.Error(); !strings.Contains(got, "slow down (status: 429)") {
		t.Errorf("Error() = %q, want the server message followed by (status: 429)", got)
	}
}

func TestAPIError_RateLimitedCodeFriendly(t *testing.T) {
	apiErr := getError(t, http.StatusTooManyRequests, `{"code":"common.rate_limited"}`)
	if apiErr.GenericMessage {
		t.Errorf("GenericMessage = true, want false for a known code")
	}
	want := "get: Too many requests. (status: 429) — rate limited; wait a moment and retry"
	if got := apiErr.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}

	apiErr = getError(t, http.StatusTooManyRequests, `{"code":"common.rate_limited","request_id":"x"}`)
	want = "get: Too many requests. (status: 429) — rate limited; wait a moment and retry [request_id: x]"
	if got := apiErr.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestAPIError_5xxHint(t *testing.T) {
	for _, status := range []int{500, 502, 503, 504} {
		got := getError(t, status, `{"message":"down"}`).Error()
		if !strings.HasSuffix(got, " — temporary server problem; retry later") {
			t.Errorf("%d: Error() = %q, want the temporary server hint last", status, got)
		}
	}
}

func TestAPIError_401UsesLoginHint(t *testing.T) {
	apiErr := getError(t, http.StatusUnauthorized, `{"message":"invalid token"}`,
		WithLoginHint(func() string { return "run 'qf login myapp' to sign in again" }))
	got := apiErr.Error()
	if !strings.Contains(got, "qf login myapp") || strings.Contains(got, "<id>") {
		t.Errorf("Error() = %q, want the login hint for myapp and no <id>", got)
	}

	// With no hint from the option, the generic placeholder stays.
	got = getError(t, http.StatusUnauthorized, `{"message":"invalid token"}`).Error()
	if !strings.HasSuffix(got, " — sign in again with 'qf login <identifier>'") {
		t.Errorf("Error() = %q, want the generic sign-in hint", got)
	}
}

func TestAPIError_403Neutral(t *testing.T) {
	withMessage := getError(t, http.StatusForbidden, `{"message":"you are not a member of this project"}`).Error()
	if !strings.HasSuffix(withMessage, "(status: 403)") {
		t.Errorf("Error() = %q, want no hint after a server message", withMessage)
	}

	noMessage := getError(t, http.StatusForbidden, `{}`).Error()
	if !strings.HasSuffix(noMessage, " — access denied for this token or project") {
		t.Errorf("Error() = %q, want the neutral access hint", noMessage)
	}

	for _, got := range []string{withMessage, noMessage} {
		if strings.Contains(got, "lacks access") {
			t.Errorf("Error() = %q, must not say the token lacks access", got)
		}
	}
}
