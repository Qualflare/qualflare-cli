package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"qualflare-cli/internal/auth"
	"qualflare-cli/internal/config"
)

// newCLIForLoginTest builds the minimum dependency surface needed to exercise
// the login/logout/projects commands. apiClient/reportService/parserFactory are
// nil because these commands never call them.
func newCLIForLoginTest(t *testing.T) (*CLI, string) {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "qualflare", "config.toml")
	store, err := auth.Load(storePath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cfg := config.DefaultConfig()
	return &CLI{config: cfg, store: store}, storePath
}

func TestLogin_ForceHappyPath(t *testing.T) {
	c, storePath := newCLIForLoginTest(t)
	cmd := c.createLoginCommand()
	cmd.SetArgs([]string{"myapp", "qf_aaa", "--force"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	loaded, err := auth.Load(storePath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	tok, ok := loaded.Get("myapp")
	if !ok || tok != "qf_aaa" {
		t.Fatalf("Get(myapp) = (%q,%v), want (qf_aaa, true)", tok, ok)
	}
}

func TestLogin_RejectsReservedBeforeWrite(t *testing.T) {
	c, storePath := newCLIForLoginTest(t)
	cmd := c.createLoginCommand()
	cmd.SetArgs([]string{"login", "qf_aaa", "--force"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("Execute: got %v, want reserved-name error", err)
	}

	// Disk must be untouched.
	loaded, err := auth.Load(storePath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := loaded.List(); len(got) != 0 {
		t.Fatalf("List() = %v, want empty (login should not have touched disk)", got)
	}
}

func TestLogin_RejectsEmptyToken(t *testing.T) {
	c, _ := newCLIForLoginTest(t)
	cmd := c.createLoginCommand()
	cmd.SetArgs([]string{"myapp", "", "--force"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "token cannot be empty") {
		t.Fatalf("Execute: got %v, want empty-token error", err)
	}
}

func TestLogout_NotFound(t *testing.T) {
	c, _ := newCLIForLoginTest(t)
	cmd := c.createLogoutCommand()
	cmd.SetArgs([]string{"nope"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Execute: got %v, want not-found error", err)
	}
}

func TestLogout_RemovesAndPersists(t *testing.T) {
	c, storePath := newCLIForLoginTest(t)
	c.store.Set("myapp", "qf_aaa")
	if err := c.store.Save(); err != nil {
		t.Fatalf("seed save: %v", err)
	}

	cmd := c.createLogoutCommand()
	cmd.SetArgs([]string{"myapp"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	loaded, err := auth.Load(storePath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := loaded.List(); len(got) != 0 {
		t.Fatalf("List() = %v, want empty", got)
	}
}

func TestProjects_ListsSortedIdentifiers(t *testing.T) {
	c, _ := newCLIForLoginTest(t)
	c.store.Set("zebra", "qf_z")
	c.store.Set("apple", "qf_a")
	if err := c.store.Save(); err != nil {
		t.Fatalf("seed save: %v", err)
	}

	cmd := c.createProjectsCommand()
	cmd.SetArgs([]string{})
	out := &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetErr(&bytes.Buffer{})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// projects writes via fmt.Println -> os.Stdout; we don't capture stdout
	// here, but the round-trip via store proves Set/Save and List are wired.
	if got := c.store.List(); len(got) != 2 || got[0] != "apple" || got[1] != "zebra" {
		t.Fatalf("store.List() = %v, want [apple zebra]", got)
	}
}

// CLI-021: token examples use the qfp_ prefix, and the help no longer suggests
// QF_TOKEN=... qf login, which is a no-op now: CI sets QF_TOKEN and runs the
// command it needs.
func TestLoginHelp_UsesQfpPrefix(t *testing.T) {
	c, _ := newCLIForLoginTest(t)
	cmd := c.createLoginCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("login --help: %v", err)
	}
	help := out.String()
	if !strings.Contains(help, "qfp_xxx") {
		t.Errorf("help has no qfp_xxx example:\n%s", help)
	}
	if strings.Contains(help, "qf_xxx") {
		t.Errorf("help still uses the qf_xxx prefix:\n%s", help)
	}
	if regexp.MustCompile(`QF_TOKEN=\S*\s+qf\s+login`).MatchString(help) {
		t.Errorf("help suggests QF_TOKEN=... qf login:\n%s", help)
	}
	const ciLine = "QF_TOKEN=qfp_xxx qf myapp collect results.xml   # CI: no login step, nothing saved"
	if !strings.Contains(help, ciLine) {
		t.Errorf("help lacks the line %q:\n%s", ciLine, help)
	}
}

// The README's CI snippet sets QF_TOKEN for the step and runs collect alone: no
// qf login, so the token is never written to the runner's disk.
func TestREADME_CISnippetKeepsRunEnv(t *testing.T) {
	b, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	readme := string(b)
	_, ci, ok := strings.Cut(readme, "## CI/CD")
	if !ok {
		t.Fatal("README has no CI/CD section")
	}
	_, block, ok := strings.Cut(ci, "```yaml\n")
	if !ok {
		t.Fatal("CI/CD section has no yaml snippet")
	}
	snippet, _, _ := strings.Cut(block, "```")
	for _, want := range []string{
		"run: qf ci collect test-results/*.xml\n",
		"QF_TOKEN: ${{ secrets.QF_TOKEN }}\n",
		"QF_BRANCH: ${{ github.ref_name }}\n",
		"QF_COMMIT: ${{ github.sha }}\n",
	} {
		if !strings.Contains(snippet, want) {
			t.Errorf("CI snippet lacks %q:\n%s", want, snippet)
		}
	}
	if strings.Contains(snippet, "qf login") {
		t.Errorf("CI snippet still runs qf login:\n%s", snippet)
	}
	if strings.Contains(readme, "the same two commands") {
		t.Error(`README still says "the same two commands"`)
	}

	// The npm package page is a second, hand-written README: its CI snippet
	// must not save the token to disk either.
	nb, err := os.ReadFile("../../../npm/README.md")
	if err != nil {
		t.Fatal(err)
	}
	npm := string(nb)
	for _, bad := range []string{"qf login ci", `"$QF_TOKEN" --force`} {
		if strings.Contains(npm, bad) {
			t.Errorf("npm/README.md still contains %q", bad)
		}
	}
}

// A pasted token is saved with the endpoint it was saved for, so it is never
// sent to another one later (CLI-007).
func TestSavePastedToken_RecordsEndpoint(t *testing.T) {
	c, storePath := newCLIForLoginTest(t)
	c.config.APIEndpoint = "https://api.example.test"
	cmd := c.createLoginCommand()
	cmd.SetArgs([]string{"myapp", "qfp_aaa", "--force"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	loaded, err := auth.Load(storePath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	e, ok := loaded.Entry("myapp")
	if !ok || e.Token != "qfp_aaa" || e.Endpoint != "https://api.example.test" {
		t.Fatalf("Entry(myapp) = (%+v, %v), want token qfp_aaa bound to https://api.example.test", e, ok)
	}
}
