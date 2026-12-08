package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"qualflare-cli/internal/oauth"
)

// An OAuth alias used against an endpoint other than its issuer is the same
// class of failure as a sign-in whose metadata names another issuer: both exit 3.
func TestCheckIssuerMismatchIsOriginMismatch(t *testing.T) {
	err := checkIssuer("a", "https://stage.example", "https://api.qualflare.com")
	if !errors.Is(err, oauth.ErrOriginMismatch) {
		t.Errorf("checkIssuer = %v, want an error that is oauth.ErrOriginMismatch", err)
	}
	if err := checkIssuer("a", "https://api.qualflare.com", "https://api.qualflare.com"); err != nil {
		t.Errorf("same origin: checkIssuer = %v, want nil", err)
	}
}

// newBoundCLI is a CLI with "myapp" saved as a pasted entry bound to saved
// ("" for a legacy entry) and requests going to current; warnings go to the
// returned buffer and API calls to the returned stub.
func newBoundCLI(t *testing.T, saved, current string) (*CLI, *bytes.Buffer, *stubAPIClient) {
	t.Helper()
	c, _ := newCLIForLoginTest(t)
	c.store.SetBound("myapp", "qfp_saved", saved)
	c.config.APIEndpoint = current
	api := &stubAPIClient{}
	c.apiClient = api
	var stderr bytes.Buffer
	c.errOut = &stderr
	return c, &stderr, api
}

func TestIdentifierCommand_RefusesTokenForOtherEndpoint(t *testing.T) {
	c, _, api := newBoundCLI(t, "https://a.example", "https://b.example")

	err := preRun(t, c, "myapp", "overview")
	if !errors.Is(err, oauth.ErrOriginMismatch) {
		t.Fatalf("pre-run = %v, want an error that is oauth.ErrOriginMismatch", err)
	}
	const want = `"myapp" was saved for https://a.example, but the API endpoint is https://b.example. Unset QF_API_URL, or run qf login myapp again.`
	if err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if got := c.config.GetAPIKey(); got != "" {
		t.Errorf("API key = %q, want none set", got)
	}

	root := c.CreateRootCommandFor([]string{"myapp", "overview"})
	root.SetArgs([]string{"myapp", "overview"})
	root.SetOut(new(strings.Builder))
	root.SetErr(new(strings.Builder))
	if err := root.Execute(); !errors.Is(err, oauth.ErrOriginMismatch) {
		t.Errorf("Execute = %v, want an error that is oauth.ErrOriginMismatch", err)
	}
	if api.calls != 0 {
		t.Errorf("api called %d times, want 0", api.calls)
	}

	t.Run("same origin written differently is allowed", func(t *testing.T) {
		c, stderr, _ := newBoundCLI(t, "https://a.example", "https://A.Example:443/api")
		if err := preRun(t, c, "myapp", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := c.config.GetAPIKey(); got != "qfp_saved" {
			t.Errorf("API key = %q, want qfp_saved", got)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want nothing", stderr.String())
		}
	})

	t.Run("validate never calls the API and is not checked", func(t *testing.T) {
		c, _, _ := newBoundCLI(t, "https://a.example", "https://b.example")
		if err := preRun(t, c, "myapp", "validate"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
	})
}

func TestIdentifierCommand_LegacyEntryWarnsOnCustomEndpoint(t *testing.T) {
	c, stderr, _ := newBoundCLI(t, "", "https://stage.example.test")
	if err := preRun(t, c, "myapp", "overview"); err != nil {
		t.Fatalf("pre-run: %v", err)
	}
	if got := c.config.GetAPIKey(); got != "qfp_saved" {
		t.Errorf("API key = %q, want qfp_saved", got)
	}
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "warning: ") || !strings.Contains(lines[0], `"myapp"`) {
		t.Errorf("stderr = %q, want one warning: line naming \"myapp\"", stderr.String())
	}

	t.Run("default endpoint is silent", func(t *testing.T) {
		c, stderr, _ := newBoundCLI(t, "", "")
		if err := preRun(t, c, "myapp", "overview"); err != nil {
			t.Fatalf("pre-run: %v", err)
		}
		if got := c.config.GetAPIKey(); got != "qfp_saved" {
			t.Errorf("API key = %q, want qfp_saved", got)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want nothing", stderr.String())
		}
	})
}
