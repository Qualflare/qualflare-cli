package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// newEnvCLI is a CLI with QF_TOKEN loaded and the identifiers saved as pasted
// entries; warnings go to the returned buffer.
func newEnvCLI(t *testing.T, envToken string, saved ...string) (*CLI, *bytes.Buffer) {
	t.Helper()
	c, _ := newCLIForLoginTest(t)
	c.config.EnvToken = envToken
	for _, id := range saved {
		c.store.Set(id, "qf_saved_"+id)
	}
	var stderr bytes.Buffer
	c.errOut = &stderr
	return c, &stderr
}

// countCommands counts the root's direct subcommands named name.
func countCommands(root *cobra.Command, name string) int {
	n := 0
	for _, sub := range root.Commands() {
		if sub.Name() == name {
			n++
		}
	}
	return n
}

func TestCreateRootCommandFor_EnvIdentifierRule(t *testing.T) {
	cases := []struct {
		name     string
		envToken string
		args     []string
		id       string
		want     int // root subcommands named id
	}{
		{"valid id and an authed command", "qfp_env", []string{"ci", "collect", "r.xml"}, "ci", 1},
		{"root flags before and between", "qfp_env", []string{"-v", "ci", "--quiet", "overview"}, "ci", 1},
		{"a resource command", "qfp_env", []string{"ci", "suites", "list"}, "ci", 1},
		{"no QF_TOKEN", "", []string{"ci", "collect", "r.xml"}, "ci", 0},
		{"second argument is a file", "qfp_env", []string{"collect", "r.xml"}, "collect", 0},
		{"second argument is not a command", "qfp_env", []string{"ci", "frobnicate"}, "ci", 0},
		{"no second argument", "qfp_env", []string{"ci"}, "ci", 0},
		{"identifier fails validation", "qfp_env", []string{"Bad_ID", "collect"}, "Bad_ID", 0},
		{"built-in command name", "qfp_env", []string{"validate", "collect"}, "validate", 1}, // the flat validate only
		{"saved identifier is not added twice", "qfp_env", []string{"saved", "overview"}, "saved", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newEnvCLI(t, tc.envToken, "saved")
			root := c.CreateRootCommandFor(tc.args)
			if got := countCommands(root, tc.id); got != tc.want {
				t.Errorf("root has %d commands named %q, want %d", got, tc.id, tc.want)
			}
		})
	}
}

// preRun runs the identifier command's pre-run for `qf <args...>`, as cobra
// would before the subcommand.
func preRun(t *testing.T, c *CLI, args ...string) error {
	t.Helper()
	root := c.CreateRootCommandFor(args)
	sub, _, err := root.Find(args)
	if err != nil {
		t.Fatalf("Find(%v): %v", args, err)
	}
	parent := sub.Parent()
	if parent == nil || parent.PersistentPreRunE == nil {
		t.Fatalf("%v did not resolve under an identifier command", args)
	}
	return parent.PersistentPreRunE(sub, nil)
}

func TestEnvToken_SelectsTokenWithoutStore(t *testing.T) {
	c, _ := newEnvCLI(t, "qfp_env")
	if err := preRun(t, c, "ci", "overview"); err != nil {
		t.Fatalf("pre-run: %v", err)
	}
	if got := c.config.GetAPIKey(); got != "qfp_env" {
		t.Errorf("API key = %q, want qfp_env", got)
	}
	if got, want := c.LoginHint(), "QF_TOKEN was rejected; check that the secret is a current token for this project"; got != want {
		t.Errorf("LoginHint() = %q, want %q", got, want)
	}
	if tok, err := c.RetryUnauthorized(t.Context(), "qfp_env"); err != nil || tok != "" {
		t.Errorf("RetryUnauthorized = %q, %v; want no retry", tok, err)
	}
}

// A saved OAuth sign-in of the same name is neither checked nor refreshed.
func TestEnvToken_OverridesStoredOAuthWithoutRefresh(t *testing.T) {
	h := stubRefreshHooks(t)
	c, _ := newEnvCLI(t, "qfp_env")
	saveOAuthAlias(t, c, testMetadata.Issuer, time.Now().Add(-time.Minute))
	c.config.APIEndpoint = "https://elsewhere.example.test" // not the issuer

	if err := runPreRun(t, c, "suites"); err != nil {
		t.Fatalf("pre-run: %v", err)
	}
	if got := c.config.GetAPIKey(); got != "qfp_env" {
		t.Errorf("API key = %q, want qfp_env", got)
	}
	if tok, err := c.RetryUnauthorized(t.Context(), "qfp_env"); err != nil || tok != "" {
		t.Errorf("RetryUnauthorized = %q, %v; want no retry", tok, err)
	}
	if len(h.discovered) != 0 || len(h.refreshed) != 0 {
		t.Errorf("discovered %v, refreshed %v; want neither", h.discovered, h.refreshed)
	}
}

func TestEnvToken_EndpointWarning(t *testing.T) {
	const want = "warning: QF_TOKEN is being sent to https://stage.example.test:8443 (QF_API_URL is not the default endpoint)\n"

	t.Run("non-default endpoint warns once per CLI", func(t *testing.T) {
		c, stderr := newEnvCLI(t, "qfp_env")
		c.config.APIEndpoint = "https://stage.example.test:8443/api"
		for range 2 {
			if err := preRun(t, c, "ci", "overview"); err != nil {
				t.Fatalf("pre-run: %v", err)
			}
		}
		if got := stderr.String(); got != want {
			t.Errorf("stderr = %q, want %q", got, want)
		}

		// The guard belongs to the CLI, not the package: a new one warns again.
		c2, stderr2 := newEnvCLI(t, "qfp_env")
		c2.config.APIEndpoint = c.config.APIEndpoint
		if err := preRun(t, c2, "ci", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := stderr2.String(); got != want {
			t.Errorf("second CLI stderr = %q, want %q", got, want)
		}
	})

	// validate sends nothing, so it selects QF_TOKEN without the warning, and
	// leaves the once-per-CLI guard for the first command that sends it.
	t.Run("a command that calls no API is silent", func(t *testing.T) {
		c, stderr := newEnvCLI(t, "qfp_env")
		c.config.APIEndpoint = "https://stage.example.test:8443/api"
		if err := preRun(t, c, "ci", "validate"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := c.config.GetAPIKey(); got != "qfp_env" {
			t.Errorf("API key = %q, want qfp_env", got)
		}
		if got := stderr.String(); got != "" {
			t.Errorf("validate stderr = %q, want nothing", got)
		}
		if err := preRun(t, c, "ci", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := stderr.String(); got != want {
			t.Errorf("overview stderr = %q, want %q", got, want)
		}
	})

	t.Run("default endpoint is silent", func(t *testing.T) {
		c, stderr := newEnvCLI(t, "qfp_env")
		if err := preRun(t, c, "ci", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if strings.Contains(stderr.String(), "warning:") {
			t.Errorf("default endpoint warned: %q", stderr.String())
		}
	})
}

// QF_TOKEN wins over a saved sign-in of the same name (D9); qf says so once, on
// stderr, so a person whose saved sign-in is being bypassed can tell.
func TestEnvToken_SavedSignInNotice(t *testing.T) {
	const notice = "warning: using QF_TOKEN from the environment instead of the saved sign-in for \"ci\"\n"

	t.Run("a saved sign-in of the same name gets one notice per CLI", func(t *testing.T) {
		c, stderr := newEnvCLI(t, "qfp_env", "ci")
		for range 2 {
			if err := preRun(t, c, "ci", "overview"); err != nil {
				t.Fatalf("pre-run: %v", err)
			}
		}
		if got := c.config.GetAPIKey(); got != "qfp_env" {
			t.Errorf("API key = %q, want qfp_env", got)
		}
		if got := stderr.String(); got != notice {
			t.Errorf("stderr = %q, want %q", got, notice)
		}
	})

	t.Run("no saved sign-in of that name is silent", func(t *testing.T) {
		c, stderr := newEnvCLI(t, "qfp_env", "other")
		if err := preRun(t, c, "ci", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := stderr.String(); got != "" {
			t.Errorf("stderr = %q, want nothing", got)
		}
	})

	t.Run("a command that calls no API is silent and leaves the notice for the next", func(t *testing.T) {
		c, stderr := newEnvCLI(t, "qfp_env", "ci")
		if err := preRun(t, c, "ci", "validate"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := stderr.String(); got != "" {
			t.Errorf("validate stderr = %q, want nothing", got)
		}
		if err := preRun(t, c, "ci", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := stderr.String(); got != notice {
			t.Errorf("overview stderr = %q, want %q", got, notice)
		}
	})

	t.Run("with a non-default endpoint both lines show, the override first", func(t *testing.T) {
		c, stderr := newEnvCLI(t, "qfp_env", "ci")
		c.config.APIEndpoint = "https://stage.example.test:8443/api"
		if err := preRun(t, c, "ci", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		want := notice + "warning: QF_TOKEN is being sent to https://stage.example.test:8443 (QF_API_URL is not the default endpoint)\n"
		if got := stderr.String(); got != want {
			t.Errorf("stderr = %q, want %q", got, want)
		}
	})
}
