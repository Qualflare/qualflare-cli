package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/oauth2"

	"qualflare-cli/internal/adapters/cli"
	qfhttp "qualflare-cli/internal/adapters/http"
	"qualflare-cli/internal/auth"
	"qualflare-cli/internal/core/ports"
	"qualflare-cli/internal/oauth"
)

// TestExitCodeForError (API-04) pins the CI-facing exit-code contract: transient
// failures (429/5xx) are distinct from auth (401), quota/forbidden (402/403), and
// not-found (404) so a pipeline can retry only what is retryable.
func TestExitCodeForError(t *testing.T) {
	cases := []struct {
		status int
		want   int
	}{
		{401, exitAuth},
		{402, exitForbidden},
		{403, exitForbidden},
		{404, exitNotFound},
		{429, exitTransient},
		{500, exitTransient},
		{503, exitTransient},
		{400, exitGeneric},
	}
	for _, tc := range cases {
		err := fmt.Errorf("send: %w", &qfhttp.APIError{StatusCode: tc.status, Message: "x"})
		if got := exitCodeForError(err); got != tc.want {
			t.Errorf("status %d: exit code = %d, want %d", tc.status, got, tc.want)
		}
	}

	// An ended OAuth sign-in exits like a rejected token.
	if got := exitCodeForError(fmt.Errorf("list: %w", auth.ErrSignInAgain)); got != exitAuth {
		t.Errorf("ErrSignInAgain: exit code = %d, want %d", got, exitAuth)
	}

	// A non-API error is generic.
	if got := exitCodeForError(errors.New("boom")); got != exitGeneric {
		t.Errorf("non-API error: exit code = %d, want %d", got, exitGeneric)
	}
}

// TestExitCodeForError_Transient (CLI-004) pins the failures that never reached
// an HTTP status: a network error, a timeout, a lock wait or a 200 answer that is
// not JSON exits 7 (retry later), while Ctrl-C and anything unclassified exit 1
// and an origin mismatch exits 3.
func TestExitCodeForError_Transient(t *testing.T) {
	refused := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	retrieve := func(status int, code string) *oauth2.RetrieveError {
		return &oauth2.RetrieveError{Response: &http.Response{StatusCode: status}, ErrorCode: code}
	}
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"connection refused inside an APIError",
			fmt.Errorf("x: %w", &qfhttp.APIError{Op: "get", Message: "failed to send request", Err: refused}), exitTransient},
		{"url.Error deadline", &url.Error{Op: "Get", URL: "https://x", Err: context.DeadlineExceeded}, exitTransient},
		{"bare deadline", context.DeadlineExceeded, exitTransient},
		{"DNS timeout", fmt.Errorf("sign in: %w", &net.DNSError{IsTimeout: true}), exitTransient},
		{"connection refused inside a url.Error",
			&url.Error{Op: "Get", URL: "https://x", Err: &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}, exitTransient},
		// resty drops a cut-off body's io.ErrUnexpectedEOF, but its typed decode
		// (the presign answer) keeps it inside the client's status-less APIError.
		{"unexpected EOF while reading a server answer",
			fmt.Errorf("x: %w", &qfhttp.APIError{Op: "upload-url", Message: "failed to request upload URL", Err: io.ErrUnexpectedEOF}), exitTransient},
		{"lock wait timeout", fmt.Errorf("lock: %w", auth.ErrLockTimeout), exitTransient},
		{"200 that is not JSON",
			&qfhttp.APIError{Op: "get", Code: qfhttp.CodeNotJSON, StatusCode: 200}, exitTransient},

		// A bad local file is 1 whatever its error wraps: a cut-off JSON report
		// gives io.ErrUnexpectedEOF, and the errno of a refused read has
		// net.Error's methods (Timeout, Temporary).
		{"cut-off report file", fmt.Errorf("failed to process test results: %w",
			&ports.ParseError{Path: "r.json", Err: fmt.Errorf("failed to parse file content: %w", io.ErrUnexpectedEOF)}), exitGeneric},
		{"unreadable report file", fmt.Errorf("failed to process test results: %w",
			&ports.ParseError{Path: "r.xml", Err: fmt.Errorf("failed to open file: %w", &fs.PathError{Op: "open", Path: "r.xml", Err: syscall.EACCES})}), exitGeneric},
		{"report tool timed out", fmt.Errorf("failed to parse test results: %w",
			&ports.ParseError{Path: "r.xcresult", Err: fmt.Errorf("xcresulttool: %w", context.DeadlineExceeded)}), exitGeneric},
		{"unexpected EOF that is not a server answer", fmt.Errorf("read: %w", io.ErrUnexpectedEOF), exitGeneric},
		{"unreadable directory", fmt.Errorf("reading the artifacts directory: %w",
			&fs.PathError{Op: "open", Path: "artifacts", Err: syscall.EACCES}), exitGeneric},

		{"Ctrl-C", context.Canceled, exitGeneric},
		{"Ctrl-C during a request", &url.Error{Op: "Get", URL: "https://x", Err: context.Canceled}, exitGeneric},
		{"400", &qfhttp.APIError{StatusCode: 400}, exitGeneric},
		{"unclassified", errors.New("boom"), exitGeneric},
		{"no token on stdin in time", fmt.Errorf("login: %w", cli.ErrNoStdinToken), exitGeneric},

		{"origin mismatch", fmt.Errorf("x: %w", oauth.ErrOriginMismatch), exitAuth},

		// A failed refresh, wrapped as auth.FreshToken wraps it; the cli package
		// test TestFreshToken_RefreshNetworkErrorExits7 checks the chain itself.
		{"refresh: connection refused",
			fmt.Errorf("refresh the sign-in for %q: %w", "myapp", fmt.Errorf("refresh the sign-in: %w", refused)), exitTransient},
		{"refresh: auth server 503",
			fmt.Errorf("refresh the sign-in for %q: %w", "myapp", fmt.Errorf("refresh the sign-in: %w", retrieve(503, ""))), exitTransient},
		{"refresh: auth server 429",
			fmt.Errorf("refresh the sign-in for %q: %w", "myapp", fmt.Errorf("refresh the sign-in: %w", retrieve(429, ""))), exitTransient},
		// Every refresh discovers first: an auth server down at discovery is
		// as temporary as at the token endpoint. So is qf login's discovery.
		{"refresh: discovery 503",
			fmt.Errorf("refresh the sign-in for %q: %w", "myapp", fmt.Errorf("fetch sign-in metadata: %w: status 503 from https://x", oauth.ErrAuthServerUnavailable)), exitTransient},
		{"login: discovery 429",
			fmt.Errorf("sign in: %w (qf login myapp --with-token pastes a token instead)", fmt.Errorf("fetch sign-in metadata: %w: status 429 from https://x", oauth.ErrAuthServerUnavailable)), exitTransient},
		{"refresh: discovery answer not JSON",
			fmt.Errorf("refresh the sign-in for %q: %w", "myapp", fmt.Errorf("parse sign-in metadata: %w: %w", oauth.ErrAuthServerUnavailable, io.ErrUnexpectedEOF)), exitTransient},
		{"refresh: discovery 403",
			fmt.Errorf("refresh the sign-in for %q: %w", "myapp", errors.New("fetch sign-in metadata: unexpected status 403 from https://x")), exitGeneric},
		{"refresh: sign-in ended", fmt.Errorf("refresh the sign-in for %q: %w", "myapp", auth.ErrSignInAgain), exitAuth},
		{"refresh: 400 with another code",
			fmt.Errorf("refresh the sign-in for %q: %w", "myapp", fmt.Errorf("refresh the sign-in: %w", retrieve(400, "invalid_request"))), exitGeneric},
	}
	for _, tc := range cases {
		if got := exitCodeForError(tc.err); got != tc.want {
			t.Errorf("%s: exit code = %d, want %d (err: %v)", tc.name, got, tc.want, tc.err)
		}
	}
}

// TestRewriteUnknownCommandError covers the `qf <identifier>` slip: cobra's raw
// "unknown command" is rewritten into a login hint, but only when the token actually
// looks like an identifier. Anything else must pass through untouched, so a genuine
// typo still reports as a typo rather than as a missing login.
func TestRewriteUnknownCommandError(t *testing.T) {
	t.Run("rewrites a valid identifier", func(t *testing.T) {
		err := rewriteUnknownCommandError(errors.New(`unknown command "myapp" for "qf"`))
		got := err.Error()
		for _, want := range []string{`no identifier "myapp"`, "qf login myapp", "to sign in", "qf projects"} {
			if !strings.Contains(got, want) {
				t.Errorf("message %q missing %q", got, want)
			}
		}
	})

	// Both cases below compare identity on purpose. The assertion is that the error is
	// returned *untouched*, which is stricter than errors.Is — that would also accept a
	// wrapped error, and wrapping here would still lose the original message the user
	// needs to see.
	t.Run("passes through non-identifier candidates", func(t *testing.T) {
		// Uppercase is not a legal identifier, so this is a real typo, not a login slip.
		in := errors.New(`unknown command "COLLECT" for "qf"`)
		if got := rewriteUnknownCommandError(in); got != in { //nolint:errorlint // identity is the assertion
			t.Errorf("expected the original error, got %v", got)
		}
	})

	t.Run("passes through unrelated errors", func(t *testing.T) {
		in := errors.New("some other failure")
		if got := rewriteUnknownCommandError(in); got != in { //nolint:errorlint // identity is the assertion
			t.Errorf("expected the original error, got %v", got)
		}
	})

	t.Run("nil stays nil", func(t *testing.T) {
		if got := rewriteUnknownCommandError(nil); got != nil {
			t.Errorf("expected nil, got %v", got)
		}
	})
}

// TestRun_401HintNamesIdentifier checks the WithLoginHint wiring: a rejected
// token tells the user to sign in again under the identifier they ran.
func TestRun_401HintNamesIdentifier(t *testing.T) {
	res := runQF(t, refuseCollect(http.StatusUnauthorized, `{"code":"auth.invalid_token","message":"invalid token"}`), nil,
		collectArgs(t)...)
	if res.exit != exitAuth {
		t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitAuth, res.stderr)
	}
	if !strings.Contains(res.stderr, "run 'qf login demo' to sign in again") {
		t.Errorf("stderr lacks the sign-in hint for demo:\n%s", res.stderr)
	}
}
