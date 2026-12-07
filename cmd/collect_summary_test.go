package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mixedJUnit has 2 passing cases and 1 failing case.
const mixedJUnit = `<testsuite name="suite" tests="3" failures="1">
  <testcase classname="pkg" name="one"/>
  <testcase classname="pkg" name="two"/>
  <testcase classname="pkg" name="three"><failure message="boom">boom</failure></testcase>
</testsuite>`

// created answers every request with 201 and the given body.
func created(body string) *apiRecorder { return newRecorder(http.StatusCreated, body) }

// mixedCollectArgs is `collect <the mixed JUnit report> --format junit` plus extra.
func mixedCollectArgs(t *testing.T, extra ...string) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "results.xml")
	if err := os.WriteFile(path, []byte(mixedJUnit), 0o600); err != nil {
		t.Fatal(err)
	}
	return append([]string{"collect", path, "--format", "junit"}, extra...)
}

func TestCollect_SuccessLineHasCounts(t *testing.T) {
	res := runQF(t, created(`{"seq":7}`), nil, mixedCollectArgs(t)...)

	if res.exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	const want = "OK Test results collected successfully (launch #7; 3 tests: 2 passed, 1 failed, 0 skipped, 0 errors)\n"
	if !strings.Contains(res.stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
	}
	if res.stdout != "" {
		t.Errorf("stdout = %q, want nothing without --output json", res.stdout)
	}
}

// A 201 without seq is still a success; the line just has no launch number.
func TestCollect_SuccessLineWithoutSeq(t *testing.T) {
	res := runQF(t, created(`{}`), nil, mixedCollectArgs(t)...)

	if res.exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	const want = "OK Test results collected successfully (3 tests: 2 passed, 1 failed, 0 skipped, 0 errors)\n"
	if !strings.Contains(res.stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
	}
	if strings.Contains(res.stderr, "launch #") {
		t.Errorf("stderr names a launch the server did not send:\n%s", res.stderr)
	}
}

func TestCollect_OutputJSONAfterUpload(t *testing.T) {
	res := runQF(t, created(`{"seq":7}`), nil, mixedCollectArgs(t, "--output", "json")...)

	if res.exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	if res.collects != 1 {
		t.Errorf("sent %d reports, want 1", res.collects)
	}
	const want = `{"launch":7,"total":3,"passed":2,"failed":1,"skipped":0,"errors":0}` + "\n"
	if res.stdout != want {
		t.Errorf("stdout = %q, want %q", res.stdout, want)
	}
	if !strings.Contains(res.stderr, "OK Test results collected successfully (launch #7; ") {
		t.Errorf("stderr lacks the OK line:\n%s", res.stderr)
	}
}

func TestCollect_DryRunLineHasCountsNoLaunch(t *testing.T) {
	res := runQF(t, created(`{"seq":7}`), nil, mixedCollectArgs(t, "--dry-run")...)

	if res.exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	if res.collects != 0 {
		t.Errorf("a dry run sent %d reports, want 0", res.collects)
	}
	const want = "OK Test results parsed successfully (dry run) (3 tests: 2 passed, 1 failed, 0 skipped, 0 errors)\n"
	if !strings.Contains(res.stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
	}
	if strings.Contains(res.stderr, "launch #") {
		t.Errorf("a dry run names a launch:\n%s", res.stderr)
	}
}

// --quiet hides the stderr OK line only; the --output json stdout line is data
// and always prints.
func TestCollect_QuietHidesSuccessLine(t *testing.T) {
	res := runQF(t, created(`{"seq":7}`), nil, mixedCollectArgs(t, "--quiet", "--output", "json")...)

	if res.exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	if res.collects != 1 {
		t.Errorf("sent %d reports, want 1", res.collects)
	}
	for _, line := range strings.Split(res.stderr, "\n") {
		if strings.HasPrefix(line, "OK ") {
			t.Errorf("--quiet printed the OK line: %q", line)
		}
	}
	const want = `{"launch":7,"total":3,"passed":2,"failed":1,"skipped":0,"errors":0}` + "\n"
	if res.stdout != want {
		t.Errorf("stdout = %q, want %q", res.stdout, want)
	}
}
