package cli

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"
)

// TestResolveLoginToken (SEC-01) covers the token sources in order: an explicit
// argv token, then the hidden prompt on a terminal, then piped stdin. QF_TOKEN
// is not one of them (D9): every command reads it directly, so qf login never
// has to save it.
func TestResolveLoginToken(t *testing.T) {
	t.Setenv("QF_TOKEN", "qfp_env")
	stubLoginHooks(t, true)
	readHiddenToken = func() (string, error) { return "qfp_prompt", nil }

	if tok, err := resolveLoginToken([]string{"id", "qfp_arg"}); err != nil || tok != "qfp_arg" {
		t.Fatalf("arg token: got %q err %v, want qfp_arg", tok, err)
	}
	if tok, err := resolveLoginToken([]string{"id"}); err != nil || tok != "qfp_prompt" {
		t.Fatalf("terminal: got %q err %v, want the prompt's qfp_prompt", tok, err)
	}

	stdinIsTerminal = func() bool { return false }
	withPipedStdin(t, "qfp_piped\n")
	if tok, err := resolveLoginToken([]string{"id"}); err != nil || tok != "qfp_piped" {
		t.Fatalf("piped stdin: got %q err %v, want qfp_piped", tok, err)
	}
}

// With QF_TOKEN set and no explicit token source, qf login saves nothing: every
// command already uses QF_TOKEN. Stdin is not read, piped or not (ruling F13).
func TestLogin_EnvTokenIsNoOp(t *testing.T) {
	for _, tty := range []bool{false, true} {
		name := "stdin not a terminal"
		if tty {
			name = "stdin a terminal"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("QF_TOKEN", "qfp_x")
			c, storePath := newCLIForLoginTest(t)
			c.config.EnvToken = "qfp_x"
			h := stubLoginHooks(t, tty)
			if !tty {
				withPipedStdin(t, "qfp_piped\n")
			}

			stderr, err := runLoginCmd(t, c, "myapp")
			if err != nil {
				t.Fatalf("login = %v, want nil", err)
			}
			const want = "QF_TOKEN is set: every qf command uses it directly and nothing is saved, so no login is needed."
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr = %q, want the line %q", stderr, want)
			}
			if _, err := os.Stat(storePath); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("store file: Stat = %v, want it not created", err)
			}
			if h.discoverCalls != 0 {
				t.Error("browser sign-in discovery ran")
			}
		})
	}
}

// With QF_TOKEN set, a token argument, --with-token or --no-browser is still an
// explicit request: the credentials it gives are saved.
func TestLogin_ExplicitWithTokenStillSaves(t *testing.T) {
	setup := func(t *testing.T) (*CLI, string, *loginHooks) {
		t.Helper()
		t.Setenv("QF_TOKEN", "qfp_env")
		c, storePath := newCLIForLoginTest(t)
		c.config.EnvToken = "qfp_env"
		return c, storePath, stubLoginHooks(t, true)
	}

	t.Run("--with-token", func(t *testing.T) {
		c, storePath, _ := setup(t)
		readHiddenToken = func() (string, error) { return "qfp_hidden", nil }
		if _, err := runLoginCmd(t, c, "myapp", "--with-token"); err != nil {
			t.Fatalf("login: %v", err)
		}
		assertPasted(t, storePath, "qfp_hidden")
	})
	t.Run("token argument", func(t *testing.T) {
		c, storePath, _ := setup(t)
		if _, err := runLoginCmd(t, c, "myapp", "qfp_arg"); err != nil {
			t.Fatalf("login: %v", err)
		}
		assertPasted(t, storePath, "qfp_arg")
	})
	t.Run("--no-browser", func(t *testing.T) {
		c, storePath, h := setup(t)
		h.succeed(time.Now().Add(time.Hour))
		if _, err := runLoginCmd(t, c, "myapp", "--no-browser"); err != nil {
			t.Fatalf("login: %v", err)
		}
		if h.loginCalls != 1 || !h.opts.NoBrowser {
			t.Errorf("sign-in calls = %d, opts = %+v; want one --no-browser sign-in", h.loginCalls, h.opts)
		}
		if got, ok := reloadEntry(t, storePath); !ok || got.AccessToken != "at-secret" {
			t.Errorf("saved entry = %+v (ok=%v), want the signed-in credentials", got, ok)
		}
	})
}
