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

// emptyPlaywright is a Playwright JSON report with no tests in it.
const emptyPlaywright = `{"config":{},"suites":[],"stats":{"expected":0}}`

// noTestsError is collect's stderr line for one file with no tests.
const noTestsError = "Error: no tests found in 1 file(s) (0 tests); nothing was uploaded. " +
	"Pass --allow-empty if an empty report is expected\n"

// writeFileIn writes one file named name with content into a new directory and
// returns the directory and the file's path.
func writeFileIn(t *testing.T, name, content string) (dir, path string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func TestCollect_EmptyDirectoryReportFailsUnlessAllowed(t *testing.T) {
	dir, _ := writeFileIn(t, "results.json", emptyPlaywright)

	res := runQF(t, created(`{"seq":7}`), nil, "collect", dir)
	if res.exit != exitGeneric {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
	}
	if res.collects != 0 {
		t.Errorf("sent %d reports, want 0", res.collects)
	}
	if !strings.Contains(res.stderr, noTestsError) {
		t.Errorf("stderr lacks %q:\n%s", noTestsError, res.stderr)
	}

	res = runQF(t, created(`{"seq":7}`), nil, "collect", dir, "--allow-empty")
	if res.exit != exitOK {
		t.Fatalf("--allow-empty: exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	if res.collects != 1 {
		t.Errorf("--allow-empty: sent %d reports, want 1", res.collects)
	}

	// QF_ALLOW_EMPTY alone is enough: the flag's false default does not undo it.
	res = runQF(t, created(`{"seq":7}`), map[string]string{"QF_ALLOW_EMPTY": "true"}, "collect", dir)
	if res.exit != exitOK {
		t.Fatalf("QF_ALLOW_EMPTY=true: exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	if res.collects != 1 {
		t.Errorf("QF_ALLOW_EMPTY=true: sent %d reports, want 1", res.collects)
	}
}

// A dry run says what a real run would do, so an empty report fails it too, in
// both of its forms.
func TestCollect_EmptyDryRunFails(t *testing.T) {
	_, path := writeFileIn(t, "results.xml", "<testsuites></testsuites>")

	for _, extra := range [][]string{{"--dry-run"}, {"--dry-run", "--output", "json"}} {
		t.Run(strings.Join(extra, " "), func(t *testing.T) {
			args := append([]string{"collect", path, "--format", "junit"}, extra...)
			res := runQF(t, created(`{"seq":7}`), nil, args...)
			if res.exit != exitGeneric {
				t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
			}
			if !strings.Contains(res.stderr, noTestsError) {
				t.Errorf("stderr lacks %q:\n%s", noTestsError, res.stderr)
			}
			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing", res.stdout)
			}
			if res.collects != 0 {
				t.Errorf("a dry run sent %d reports, want 0", res.collects)
			}

			res = runQF(t, created(`{"seq":7}`), nil, append(args, "--allow-empty")...)
			if res.exit != exitOK {
				t.Fatalf("--allow-empty: exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
			}
		})
	}
}

func TestValidate_ZeroTestsIsInvalid(t *testing.T) {
	_, path := writeFileIn(t, "results.xml", "<testsuites></testsuites>")

	res := runQFWith(t, runOpts{args: []string{"validate", path}})
	if res.exit != exitGeneric {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
	}
	want := "ERR " + path + ": invalid - no tests found (use --allow-empty if this is expected)\n"
	if !strings.Contains(res.stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
	}

	res = runQFWith(t, runOpts{args: []string{"validate", path, "--allow-empty"}})
	if res.exit != exitOK {
		t.Fatalf("--allow-empty: exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	want = "OK " + path + ": valid (junit, 0 tests)\n"
	if !strings.Contains(res.stderr, want) {
		t.Errorf("--allow-empty: stderr lacks %q:\n%s", want, res.stderr)
	}
}
