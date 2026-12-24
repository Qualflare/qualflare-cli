package junitxml

import (
	"strings"
	"testing"
	"time"

	"qualflare-cli/internal/core/domain"
)

// TestParse_NestedTestSuiteCasesNotDropped (CLI-H8) proves that a failing test
// inside a nested <testsuite> is captured, not silently discarded. Before the
// fix the parser decoded only direct <testcase> children of a top-level suite,
// so the nested failure vanished and the launch reported all-green.
func TestParse_NestedTestSuiteCasesNotDropped(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="outer">
    <testcase name="outerPass" classname="Outer"/>
    <testsuite name="inner">
      <testcase name="innerFail" classname="Inner">
        <failure message="boom">stack</failure>
      </testcase>
    </testsuite>
  </testsuite>
</testsuites>`

	suite, err := Parse(strings.NewReader(xml), domain.FrameworkJUnit)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(suite.Cases) != 2 {
		t.Fatalf("got %d cases, want 2 (outerPass + innerFail); nested cases dropped", len(suite.Cases))
	}
	var sawFail bool
	for _, c := range suite.Cases {
		if c.Name == "innerFail" && c.Status == domain.StatusFailed {
			sawFail = true
		}
	}
	if !sawFail {
		t.Fatalf("nested failing case missing or not marked failed: %+v", suite.Cases)
	}
	if suite.Failed != 1 || suite.Passed != 1 {
		t.Fatalf("counts = passed:%d failed:%d, want passed:1 failed:1", suite.Passed, suite.Failed)
	}
	if suite.GetStatus() != domain.StatusFailed {
		t.Fatalf("suite status = %s, want failed", suite.GetStatus())
	}
}

// TestParse_EmptyDocumentHasNonNilCases (SYNC-06) ensures an empty report yields
// a non-nil (JSON `[]`, not `null`) Cases slice and a stamped Category, so it
// does not 400 the server's `required` validation and take a multi-file upload
// down with it.
func TestParse_EmptyDocumentHasNonNilCases(t *testing.T) {
	suite, err := Parse(strings.NewReader(`<?xml version="1.0"?><testsuites></testsuites>`), domain.FrameworkJUnit)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if suite.Cases == nil {
		t.Fatal("empty-document Cases is nil; must be a non-nil empty slice to marshal as []")
	}
	if suite.Category == "" {
		t.Fatal("empty-document Category is unset")
	}
}

// TestParse_NonUTF8Encoding (BUG-12) confirms a report declaring a non-UTF-8
// charset decodes instead of hard-erroring the whole upload.
func TestParse_NonUTF8Encoding(t *testing.T) {
	// "café" encoded as ISO-8859-1: é = 0xE9.
	body := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?>" +
		"<testsuites><testsuite name=\"s\"><testcase name=\"caf\xe9\" classname=\"C\"/></testsuite></testsuites>"
	suite, err := Parse(strings.NewReader(body), domain.FrameworkJUnit)
	if err != nil {
		t.Fatalf("Parse rejected a non-UTF-8 report: %v", err)
	}
	if len(suite.Cases) != 1 {
		t.Fatalf("got %d cases, want 1", len(suite.Cases))
	}
	if !strings.Contains(suite.Cases[0].Name, "caf") {
		t.Fatalf("decoded name = %q, want it to contain 'caf'", suite.Cases[0].Name)
	}
}

// nodeTestReport is what `node --test --test-reporter=junit` (Node 22) wrote for
// a file with one describe() block and three tests outside it, stack shortened.
// Node puts a test that is not inside describe() directly under <testsuites>.
const nodeTestReport = `<?xml version="1.0" encoding="utf-8"?>
<testsuites>
	<testcase name="adds two numbers" time="0.001009" classname="test"/>
	<testsuite name="subtraction" time="0.000239" disabled="0" errors="0" tests="1" failures="0" skipped="0" hostname="localhost">
		<testcase name="subtracts" time="0.000074" classname="test"/>
	</testsuite>
	<testcase name="fails outside a suite" time="0.000809" classname="test" failure="Expected values to be strictly equal:1 !== 2">
		<failure type="testCodeFailure" message="Expected values to be strictly equal:1 !== 2">
[Error [ERR_TEST_FAILURE]: Expected values to be strictly equal:

1 !== 2
]
		</failure>
	</testcase>
	<testcase name="is skipped outside a suite" time="0.000146" classname="test">
		<skipped type="skipped" message="not ready"/>
	</testcase>
	<!-- tests 4 -->
</testsuites>`

// TestParse_CasesOutsideASuiteNotDropped (QF-255) proves that tests directly
// under <testsuites> are read. Before the fix only the one inside a <testsuite>
// was, so this report uploaded as 1 passed and its failure vanished.
func TestParse_CasesOutsideASuiteNotDropped(t *testing.T) {
	suite, err := Parse(strings.NewReader(nodeTestReport), domain.FrameworkJUnit)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	want := map[string]domain.Status{
		"adds two numbers":           domain.StatusPassed,
		"subtracts":                  domain.StatusPassed,
		"fails outside a suite":      domain.StatusFailed,
		"is skipped outside a suite": domain.StatusSkipped,
	}
	if len(suite.Cases) != len(want) {
		t.Fatalf("got %d cases, want %d: %+v", len(suite.Cases), len(want), suite.Cases)
	}
	for _, c := range suite.Cases {
		if c.Status != want[c.Name] {
			t.Errorf("case %q: status = %q, want %q", c.Name, c.Status, want[c.Name])
		}
		if c.Name == "fails outside a suite" && !strings.Contains(c.Error, "Expected values to be strictly equal") {
			t.Errorf("failing case lost its message: %q", c.Error)
		}
	}
	if suite.TotalTests != 4 || suite.Passed != 2 || suite.Failed != 1 || suite.Skipped != 1 {
		t.Errorf("counts = total:%d passed:%d failed:%d skipped:%d, want 4/2/1/1",
			suite.TotalTests, suite.Passed, suite.Failed, suite.Skipped)
	}
	if suite.GetStatus() != domain.StatusFailed {
		t.Errorf("suite status = %s, want failed", suite.GetStatus())
	}
	// The suite's own time, plus the time of each case outside it.
	want2203 := 2203 * time.Microsecond
	if diff := (suite.Duration - want2203).Abs(); diff > time.Microsecond {
		t.Errorf("duration = %s, want %s", suite.Duration, want2203)
	}
}

// TestParse_OnlyCasesOutsideASuite (QF-255): a report with no <testsuite> at all
// is a real run, not an empty one.
func TestParse_OnlyCasesOutsideASuite(t *testing.T) {
	suite, err := Parse(strings.NewReader(`<testsuites>
	<testcase name="a" time="0.5" classname="test"/>
	<testcase name="b" time="0.25" classname="test"/>
</testsuites>`), domain.FrameworkJUnit)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if suite.TotalTests != 2 || suite.Passed != 2 {
		t.Fatalf("counts = total:%d passed:%d, want 2/2", suite.TotalTests, suite.Passed)
	}
	if suite.Name != "JUnit Test Results" {
		t.Errorf("name = %q, want the name every unnamed report gets", suite.Name)
	}
	if suite.Duration != 750*time.Millisecond {
		t.Errorf("duration = %s, want 750ms", suite.Duration)
	}
}
