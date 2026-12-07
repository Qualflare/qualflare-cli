package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"qualflare-cli/internal/auth"
	"qualflare-cli/internal/oauth"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Seams the tests replace: whether stdin is a terminal, the hidden token prompt,
// and the OAuth calls.
var (
	stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
	readHiddenToken = func() (string, error) {
		s, err := readSecret(os.Stderr, "API token: ")
		if err != nil {
			return "", fmt.Errorf("read token: %w", err)
		}
		return strings.TrimSpace(s), nil
	}
	discoverOAuth = oauth.Discover
	runOAuthLogin = oauth.Login
	// readSecret writes label to w and reads a line from the terminal without
	// echo. It needs a terminal: browser sign-in, and with it the --no-browser
	// code prompt, only runs when stdin is one.
	readSecret = func(w io.Writer, label string) (string, error) {
		if !stdinIsTerminal() {
			return "", errors.New("a hidden prompt needs a terminal on stdin")
		}
		_, _ = fmt.Fprint(w, label)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		_, _ = fmt.Fprintln(w)
		return string(b), err
	}
	// saveTerminal records stdin's terminal state and returns a func restoring it.
	saveTerminal = func() func() {
		fd := int(os.Stdin.Fd())
		st, err := term.GetState(fd)
		if err != nil {
			return func() {}
		}
		return func() { _ = term.Restore(fd, st) }
	}
)

// errSignInCancelled is what Ctrl-C during a browser sign-in reports.
var errSignInCancelled = errors.New("sign-in cancelled")

// aliasError fills the alias into an oauth message that names "<alias>".
type aliasError struct {
	id  string
	err error
}

func (e aliasError) Error() string { return strings.ReplaceAll(e.err.Error(), "<alias>", e.id) }
func (e aliasError) Unwrap() error { return e.err }

type loginFlags struct {
	force     bool
	noBrowser bool
	withToken bool
}

func (c *CLI) createLoginCommand() *cobra.Command {
	var flags loginFlags

	cmd := &cobra.Command{
		Use:   "login <identifier> [token]",
		Short: "Sign in and save credentials for a project under a local identifier",
		Long: `Sign in and save the credentials under a local identifier (alias) so other
commands can reference it as the first positional argument.

On a terminal with no token supplied, qf signs you in through the browser.
--no-browser prints a URL to open on any device and asks for the code it shows.

A token may be supplied instead (in order of precedence): as the second argument,
by a hidden prompt with --with-token, or piped on stdin. Passing it as an argument
exposes it to the process list and shell history, so prefer the prompt or a pipe.

CI needs no login: set QF_TOKEN and every qf command uses it directly, kept in
memory and never saved. With QF_TOKEN set, qf login does nothing unless a token
argument, --with-token or --no-browser is given (stdin is not read). QF_TOKEN
also wins over a saved sign-in of the same name; a command that calls the API
then says so on stderr.

Replacing an identifier that holds a browser sign-in asks the server to revoke
the old sign-in once the new credentials are saved.

Examples:
  qf login myapp                  # sign in through the browser
  qf login myapp --no-browser     # sign in on another device, paste the code
  qf login myapp --with-token     # paste a token at a hidden prompt
  echo qfp_xxx | qf login myapp   # piped stdin
  qf login myapp qfp_xxx --force  # explicit arg (discouraged)
  QF_TOKEN=qfp_xxx qf myapp collect results.xml   # CI: no login step, nothing saved`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.runLogin(cmd, args, flags)
		},
	}

	cmd.Flags().BoolVar(&flags.force, "force", false, "Overwrite an existing identifier without confirmation")
	cmd.Flags().BoolVar(&flags.noBrowser, "no-browser", false, "Sign in without opening a browser here: open the printed URL anywhere and paste the code")
	cmd.Flags().BoolVar(&flags.withToken, "with-token", false, "Paste an API token at a hidden prompt instead of signing in through the browser")
	cmd.MarkFlagsMutuallyExclusive("no-browser", "with-token")
	return cmd
}

// envLoginNoOp is what qf login prints, saving nothing, when QF_TOKEN is
// set and no explicit token source was given.
const envLoginNoOp = "QF_TOKEN is set: every qf command uses it directly and nothing is saved, so no login is needed."

// runLogin validates the identifier and saves credentials for it. With QF_TOKEN
// set and no explicit source (a token argument, --with-token or --no-browser) it
// saves nothing: every command already uses QF_TOKEN (D9). With no token
// supplied on a terminal it signs in through the browser; otherwise it resolves a
// pasted token. An existing identifier is only replaced with --force or an
// interactive confirmation, so a re-login can't silently discard a working token.
func (c *CLI) runLogin(cmd *cobra.Command, args []string, flags loginFlags) error {
	id := args[0]
	if err := auth.Validate(id); err != nil {
		return err
	}
	// Stdin is not a source here: a non-terminal stdin cannot be told from a
	// pipe without reading it, and a read can hang an agent's shell (F13).
	if c.config.EnvToken != "" && len(args) < 2 && !flags.withToken && !flags.noBrowser {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), envLoginNoOp)
		return nil
	}
	if flags.noBrowser {
		if err := checkNoBrowser(args); err != nil {
			return err
		}
	}
	if useBrowserSignIn(args, flags) {
		return c.loginWithOAuth(cmd, id, flags)
	}

	token, err := resolveLoginToken(args)
	if err != nil {
		return err
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("token cannot be empty")
	}
	if ok, err := c.confirmReplace(id, flags.force); err != nil || !ok {
		return err
	}
	return c.savePastedToken(cmd.Context(), cmd.ErrOrStderr(), id, token)
}

// useBrowserSignIn reports whether no token source was given and a person is at
// the terminal: no token argument, no --with-token, stdin a TTY.
func useBrowserSignIn(args []string, flags loginFlags) bool {
	return len(args) < 2 && !flags.withToken && stdinIsTerminal()
}

// checkNoBrowser refuses --no-browser where it cannot apply: a token argument
// would be used instead, or there is no terminal to paste the code into (stdin
// would even be read for a token).
func checkNoBrowser(args []string) error {
	switch {
	case len(args) == 2:
		return errors.New("--no-browser signs in through the browser and cannot be used with a token argument")
	case !stdinIsTerminal():
		return errors.New("--no-browser needs a terminal to paste the sign-in code into, and stdin is not one")
	}
	return nil
}

// loginWithOAuth confirms an overwrite first, then signs in through the
// authorization server the API advertises. A server without one falls back to
// the hidden token prompt.
func (c *CLI) loginWithOAuth(cmd *cobra.Command, id string, flags loginFlags) error {
	if ok, err := c.confirmReplace(id, flags.force); err != nil || !ok {
		return err
	}
	out := cmd.ErrOrStderr()
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()

	md, err := discoverOAuth(ctx, c.config.GetAPIEndpoint())
	if errors.Is(err, oauth.ErrNoAuthServer) {
		stop() // let Ctrl-C end the prompt as it does elsewhere
		_, _ = fmt.Fprintln(out, "This server has no browser sign-in; paste a token instead.")
		token, err := readHiddenToken()
		if err != nil {
			return err
		}
		if strings.TrimSpace(token) == "" {
			return errors.New("token cannot be empty")
		}
		// ctx was cancelled by stop(); revoke a replaced sign-in on the command's.
		return c.savePastedToken(cmd.Context(), out, id, strings.TrimSpace(token))
	}
	if errors.Is(err, context.Canceled) {
		return errSignInCancelled
	}
	if err != nil {
		return fmt.Errorf("sign in: %w (qf login %s --with-token pastes a token instead)", err, id)
	}

	// The --no-browser code prompt turns echo off; if Ctrl-C abandons it, the
	// terminal is put back as it was before the sign-in.
	restore := saveTerminal()
	defer restore()
	cred, err := runOAuthLogin(ctx, md, oauth.LoginOptions{
		NoBrowser:   flags.noBrowser,
		OpenBrowser: oauth.OpenBrowser,
		Prompt:      func(label string) (string, error) { return readSecret(out, label) },
		Out:         out,
		Timeout:     oauth.DefaultTimeout,
	})
	switch {
	case errors.Is(err, context.Canceled):
		return errSignInCancelled
	case errors.Is(err, oauth.ErrTimeout):
		return aliasError{id: id, err: err}
	case err != nil:
		return err
	}
	entry := auth.Identifier{
		Kind:         auth.KindOAuth,
		AccessToken:  cred.AccessToken,
		RefreshToken: cred.RefreshToken,
		ExpiresAt:    cred.ExpiresAt,
		Issuer:       md.Issuer,
	}
	if err := c.saveReplacing(ctx, out, id, func(s *auth.Store) { s.SetOAuth(id, entry) }); err != nil {
		return err
	}
	if !c.config.IsQuiet() {
		_, _ = fmt.Fprintf(out, "Signed in. Saved identifier %q. Use it as the first arg, e.g. qf %s cases.\n", id, id)
	}
	return nil
}

// confirmReplace returns true when id may be written: it is new, --force was
// given, or the user confirmed. A declined confirmation prints why and returns
// false with no error.
func (c *CLI) confirmReplace(id string, force bool) (bool, error) {
	if !c.store.Has(id) || force {
		return true, nil
	}
	ok, err := confirmOverwrite(id)
	if err != nil {
		return false, err
	}
	if !ok {
		c.printInfo("Aborted; identifier %q unchanged.", id)
	}
	return ok, nil
}

// savePastedToken saves token under id, bound to the API endpoint in use now,
// so a later QF_API_URL naming another server cannot receive it.
func (c *CLI) savePastedToken(ctx context.Context, out io.Writer, id, token string) error {
	endpoint := c.config.GetAPIEndpoint()
	if err := c.saveReplacing(ctx, out, id, func(s *auth.Store) { s.SetBound(id, token, endpoint) }); err != nil {
		return err
	}
	c.printSuccess("Saved identifier %q. Use it as the first arg, e.g. `qf %s cases`.", id, id)
	return nil
}

// saveReplacing saves id through change and then revokes, best effort, the
// OAuth sign-in it replaced (the entry on disk under the lock), so a re-login
// does not leave the old grant live on the server. A failed revocation is a
// warning on out; the new credentials stay saved.
func (c *CLI) saveReplacing(ctx context.Context, out io.Writer, id string, change func(*auth.Store)) error {
	var replaced auth.Identifier
	err := c.saveLocked(func(s *auth.Store) {
		replaced, _ = s.Entry(id)
		change(s)
	})
	if err != nil {
		return err
	}
	if err := revokeSignIn(ctx, replaced); err != nil {
		_, _ = fmt.Fprintf(out, "warning: could not revoke the previous sign-in for %q on the server (%v).\n", id, err)
	}
	return nil
}

// saveLocked applies change to the store as it is on disk, under the store's
// file lock, so a concurrent qf process writing another entry is not undone.
func (c *CLI) saveLocked(change func(*auth.Store)) error {
	return c.updateLocked(context.Background(), func(s *auth.Store) error { change(s); return nil })
}

// updateLocked is saveLocked for a change that can refuse: its error is
// returned as it is and nothing is saved. Waiting for the lock ends when ctx is
// done or after auth.LockWait.
func (c *CLI) updateLocked(ctx context.Context, change func(*auth.Store) error) error {
	path := c.store.Path()
	var changeErr error
	err := auth.WithFileLockContext(ctx, path, func() error {
		fresh, err := auth.Load(path)
		if err != nil {
			return err
		}
		if changeErr = change(fresh); changeErr != nil {
			return changeErr
		}
		if err := fresh.Save(); err != nil {
			return err
		}
		c.store = fresh
		return nil
	})
	if changeErr != nil {
		return changeErr
	}
	if err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	return nil
}

// resolveLoginToken resolves the API token WITHOUT requiring it on the command
// line (where it leaks to the process list and shell history) — SEC-01. Order:
// explicit argv (back-compat) → hidden interactive prompt on a TTY → piped
// stdin. QF_TOKEN is not a source: commands read it directly and it is never
// saved (D9).
func resolveLoginToken(args []string) (string, error) {
	// cobra.RangeArgs(1, 2) already bounds this, and the length check makes the index
	// safe regardless; gosec's analysis cannot see through either.
	if len(args) == 2 {
		return args[1], nil //nolint:gosec // G602: guarded by the length check above
	}
	if stdinIsTerminal() {
		return readHiddenToken()
	}
	return readStdinToken()
}

// stdinTokenWait bounds the read of a token piped on stdin; tests shorten it.
var stdinTokenWait = 30 * time.Second

// ErrNoStdinToken means stdin is not a terminal and gave no token (no EOF)
// within stdinTokenWait: an agent shell or a CI step with an inherited pipe.
var ErrNoStdinToken = errors.New("no token received on stdin")

func noStdinTokenError() error {
	return fmt.Errorf("%w within %s: set QF_TOKEN in the environment (no login needed), or run qf login in a terminal",
		ErrNoStdinToken, stdinTokenWait)
}

// readStdinToken reads stdin to EOF, giving up after stdinTokenWait. On a
// timeout the reader goroutine stays blocked until stdin closes; the process
// is about to exit with the error anyway.
func readStdinToken() (string, error) {
	type result struct {
		b   []byte
		err error
	}
	in := os.Stdin
	results := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(in)
		results <- result{b, err}
	}()
	timer := time.NewTimer(stdinTokenWait)
	defer timer.Stop()
	select {
	case r := <-results:
		if r.err != nil {
			return "", fmt.Errorf("read token from stdin: %w", r.err)
		}
		return strings.TrimSpace(string(r.b)), nil
	case <-timer.C:
		return "", noStdinTokenError()
	}
}

// confirmOverwrite prompts on stdin for [y/N]. Fails closed on non-TTY stdin.
func confirmOverwrite(id string) (bool, error) {
	if !stdinIsTerminal() {
		return false, fmt.Errorf("identifier %q already exists; cannot prompt because stdin is not a terminal — use --force to overwrite", id)
	}
	fmt.Fprintf(os.Stderr, "Identifier %q already exists. Overwrite? [y/N]: ", id)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		return false, fmt.Errorf("read confirmation: %w", err)
	}
	line = strings.TrimSpace(strings.ToLower(line))
	return line == "y" || line == "yes", nil
}
