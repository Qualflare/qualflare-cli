package newman

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qualflare-cli/internal/core/domain"
)

// A report Newman 6.2.3 wrote, without the response bodies: two rounds, folders, a collection
// with a description, a request that fails only in the second round and one without an answer.
func parseRealReport(t *testing.T) *domain.Suite {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "newman-6.2.3.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	suite, err := New().Parse(f)
	if err != nil {
		t.Fatalf("a real report was refused: %v", err)
	}
	return suite
}

func TestNewmanParser_RealReport(t *testing.T) {
	suite := parseRealReport(t)

	if suite.Name != "Shop API" || suite.Duration <= 0 || suite.Assertions != 2 {
		t.Errorf("suite = %q, %v, %d assertions; want Shop API, a duration, 2", suite.Name, suite.Duration, suite.Assertions)
	}

	type result struct {
		name, fullTitle string
		status          domain.Status
	}
	round := func(get domain.Status) []result {
		return []result{
			{"Get", "Cart › Get", get},
			{"Get", "Cart › Items › Get", domain.StatusPassed},
			{"Get", "Get", domain.StatusPassed},
			{"Down", "Down", domain.StatusFailed},
		}
	}
	want := append(round(domain.StatusPassed), round(domain.StatusFailed)...)
	if len(suite.Cases) != len(want) {
		t.Fatalf("got %d cases, want %d", len(suite.Cases), len(want))
	}
	for i, c := range suite.Cases {
		if got := (result{c.Name, c.Properties["fullTitle"], c.Status}); got != want[i] {
			t.Errorf("case %d = %+v, want %+v", i, got, want[i])
		}
	}
}

// With --bail, a pre-request script that fails ends the run before the request, so the failure is
// of a round without an execution.
func TestNewmanParser_FailureOfARoundThatDidNotRun(t *testing.T) {
	suite, err := New().Parse(strings.NewReader(`{"collection": {"info": {"name": "Shop API"}}, "run": {
		"executions": [{"cursor": {"ref": "round-1"}, "item": {"id": "a", "name": "Get"}, "assertions": [{"assertion": "before"}]}],
		"failures": [{"cursor": {"ref": "round-2"}, "source": {"id": "a"}, "error": {"message": "bad"}}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if suite.Failed != 1 {
		t.Errorf("Failed = %d, want 1: the failure was lost", suite.Failed)
	}
}

// Reports that do not say which round a failure belongs to still fail the request.
func TestNewmanParser_FailureWithoutRound(t *testing.T) {
	p := &Parser{}
	e := exec()
	e.Cursor.Ref = "round-1"
	if got := p.convertExecution(e, map[string][]Failure{"a": {{Error: Error{Message: "bad"}}}}); got.Status != domain.StatusFailed {
		t.Errorf("Status = %q, want failed", got.Status)
	}
}
