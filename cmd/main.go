package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"syscall"

	"golang.org/x/oauth2"

	"qualflare-cli/internal/adapters/cli"
	qfhttp "qualflare-cli/internal/adapters/http"
	"qualflare-cli/internal/adapters/parsers/factory"
	"qualflare-cli/internal/auth"
	"qualflare-cli/internal/config"
	"qualflare-cli/internal/core/ports"
	"qualflare-cli/internal/core/services"
	"qualflare-cli/internal/exitcode"
	"qualflare-cli/internal/oauth"
)

// Exit codes let CI and agents tell failure classes apart (API-04, CLI-004):
// 7 is temporary (retry later; a failed upload may already be recorded, so
// check the project's launches before uploading again), while a rejected token,
// a plan limit or a missing resource will fail the same way again. The codes and
// their meanings live in internal/exitcode; these aliases keep the names the
// tests use.
//
// collect --warn-on-plan-limit handles one 402 itself, the plan-limit refusal, and
// returns no error for it, so that run exits 0 without reaching exitCodeForError.
const (
	exitOK        = exitcode.OK
	exitGeneric   = exitcode.Generic
	exitAuth      = exitcode.Auth      // 401, sign-in ended, issuer or endpoint mismatch
	exitForbidden = exitcode.Forbidden // 402/403 — plan limit or access denied
	exitNotFound  = exitcode.NotFound  // 404
	exitTransient = exitcode.Transient // 429, 5xx, network error, timeout — retry later
)

// exitCodeForError maps an error to an exit code. The checks run in order:
//   - a report file that cannot be read or parsed is a bad file (1), whatever
//     its error wraps: a cut-off JSON report gives io.ErrUnexpectedEOF, an
//     unreadable one an errno, neither of them worth a retry;
//   - an ended OAuth sign-in or an origin mismatch is a rejected token (3);
//   - an APIError for a 2xx answer that is not JSON is transient (7), checked
//     before the status switch because it carries status 200;
//   - an APIError with a status maps by status, an unmapped one to 1;
//   - an APIError without a status whose cause is an unexpected EOF is an
//     answer cut off on the way, which is transient (7);
//   - an auth server answering 429 or 5xx, at discovery or at the token
//     endpoint, or a discovery answer that is not JSON, is transient (7);
//   - Ctrl-C is not retryable (1), checked before net.Error because a
//     *url.Error wrapping context.Canceled is a net.Error;
//   - a lock wait timeout, a deadline or a network error is transient (7);
//   - anything else is 1.
func exitCodeForError(err error) int {
	if errors.Is(err, ports.ErrParse) {
		return exitGeneric
	}
	if errors.Is(err, auth.ErrSignInAgain) || errors.Is(err, oauth.ErrOriginMismatch) {
		return exitAuth
	}
	var apiErr *qfhttp.APIError
	if errors.As(err, &apiErr) {
		if apiErr.Code == qfhttp.CodeNotJSON {
			return exitTransient
		}
		switch {
		case apiErr.StatusCode == http.StatusUnauthorized:
			return exitAuth
		case apiErr.StatusCode == http.StatusPaymentRequired || apiErr.StatusCode == http.StatusForbidden:
			return exitForbidden
		case apiErr.StatusCode == http.StatusNotFound:
			return exitNotFound
		case apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500:
			return exitTransient
		case apiErr.StatusCode > 0:
			return exitGeneric
		case errors.Is(apiErr, io.ErrUnexpectedEOF):
			return exitTransient
		}
	}
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) && retrieveErr.Response != nil {
		if sc := retrieveErr.Response.StatusCode; sc == http.StatusTooManyRequests || sc >= 500 {
			return exitTransient
		}
	}
	if errors.Is(err, oauth.ErrAuthServerUnavailable) {
		return exitTransient
	}
	if errors.Is(err, context.Canceled) {
		return exitGeneric
	}
	if errors.Is(err, auth.ErrLockTimeout) || errors.Is(err, context.DeadlineExceeded) || isNetworkError(err) {
		return exitTransient
	}
	return exitGeneric
}

// isNetworkError reports whether err carries a failed request: a net.Error,
// such as the *url.Error or *net.OpError around a refused dial. errors.As stops
// at the outermost net.Error in the chain. A syscall.Errno has net.Error's
// methods too, so when that outermost one is a bare errno, no request failed:
// it came from a local file operation (a report or directory qf may not read).
func isNetworkError(err error) bool {
	var netErr net.Error
	if !errors.As(err, &netErr) {
		return false
	}
	_, local := netErr.(syscall.Errno)
	return !local
}

func main() {
	os.Exit(run())
}

func run() int {
	// Initialize configuration
	cfg, err := config.NewConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}

	// Initialize parser factory
	parserFactory := factory.NewParserFactory()

	// Initialize HTTP client. A 401 asks the CLI for a refreshed OAuth token,
	// and for the sign-in hint its error shows (cliApp is assigned below,
	// before any command runs).
	var cliApp *cli.CLI
	httpClient := qfhttp.NewHTTPClient(cfg,
		qfhttp.WithUnauthorizedRetry(func(ctx context.Context, rejected string) (string, error) {
			return cliApp.RetryUnauthorized(ctx, rejected)
		}),
		qfhttp.WithLoginHint(func() string { return cliApp.LoginHint() }))
	defer httpClient.Close()

	// Initialize report service
	reportService := services.NewReportService(parserFactory, httpClient, cfg)

	// Load auth store (returns an empty in-memory store if the file is missing)
	storePath, err := auth.DefaultPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: locate config path: %v\n", err)
		return 1
	}
	store, err := auth.Load(storePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}

	// Initialize CLI
	cliApp = cli.NewCLI(reportService, cfg, parserFactory, httpClient, store)

	// Create and execute root command
	cmd := cliApp.CreateRootCommand()
	if err := cmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", rewriteUnknownCommandError(err))
		return exitCodeForError(err)
	}
	return exitOK
}

var unknownCommandPattern = regexp.MustCompile(`^unknown command "([^"]+)" for "qf"`)

// rewriteUnknownCommandError turns cobra's `unknown command "X" for "qf"` into
// a friendly hint when X looks like an identifier the user probably meant to
// log in with, or to use with QF_TOKEN.
func rewriteUnknownCommandError(err error) error {
	if err == nil {
		return nil
	}
	m := unknownCommandPattern.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	candidate := m[1]
	if auth.Validate(candidate) != nil {
		return err
	}
	return fmt.Errorf("no identifier %q configured. Run 'qf login %s' to sign in, or set QF_TOKEN to use qf without logging in. (See 'qf projects' for the list.)", candidate, candidate)
}
