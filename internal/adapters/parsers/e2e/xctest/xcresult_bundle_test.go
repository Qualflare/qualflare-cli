package xctest

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"qualflare-cli/internal/core/domain"
)

// These tests read a bundle through ParsePath, with a stand-in for `xcrun` on
// PATH, so they run where there is no Xcode (CI is Linux). The JSON is real
// xcresulttool output (Xcode 27.3) cut down to the fields that matter, with the
// device ids replaced.

// fakeXcrun answers the three xcresulttool commands the parser uses.
type fakeXcrun struct {
	dir string
}

var notFileSafe = regexp.MustCompile(`[^A-Za-z0-9]`)

// newFakeXcrun puts an `xcrun` on PATH that serves tests as the test listing,
// an empty activity list for every test, and no attachments.
func newFakeXcrun(t *testing.T, tests string) *fakeXcrun {
	t.Helper()
	f := &fakeXcrun{dir: t.TempDir()}
	script := `#!/bin/sh
dir='` + f.dir + `'
echo "$*" >> "$dir/calls.log"
all="$*"
while [ $# -gt 0 ]; do
  case "$1" in
    --test-id) id=$2 ;;
    --output-path) out=$2 ;;
  esac
  shift
done
case "$all" in
  *"test-results tests "*) cat "$dir/tests.json" ;;
  *"test-results activities "*)
    file="$dir/activities-$(printf %s "$id" | tr -c 'A-Za-z0-9' _).json"
    if [ -f "$dir/activities-fail" ]; then echo "activities are broken" >&2; exit 1; fi
    if [ -f "$file" ]; then cat "$file"; else echo '{"testRuns":[]}'; fi ;;
  *"export attachments "*) cp "$dir"/export/* "$out"/ ;;
  *) echo "unexpected: $all" >&2; exit 64 ;;
esac
`
	f.write(t, "xcrun", script, 0o755)
	f.write(t, "tests.json", tests, 0o644)
	f.write(t, "calls.log", "", 0o644)
	if err := os.Mkdir(filepath.Join(f.dir, "export"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, "export/manifest.json", "[]", 0o644)
	t.Setenv("PATH", f.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	return f
}

func (f *fakeXcrun) write(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeXcrun) activities(t *testing.T, testID, content string) {
	t.Helper()
	f.write(t, "activities-"+notFileSafe.ReplaceAllString(testID, "_")+".json", content, 0o644)
}

func (f *fakeXcrun) calls(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "calls.log"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func bundleDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "TestResults.xcresult")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func parseBundle(t *testing.T) (*domain.Suite, map[string]domain.Case) {
	t.Helper()
	suite, err := New().ParsePath(bundleDir(t))
	if err != nil {
		t.Fatalf("ParsePath: %v", err)
	}
	byID := make(map[string]domain.Case, len(suite.Cases))
	for _, c := range suite.Cases {
		byID[c.ID] = c
	}
	return suite, byID
}

// inPlan wraps Test Case nodes in the plan, bundle and suite levels.
func inPlan(cases ...string) string {
	return `{"testNodes":[{"name":"Edge","nodeType":"Test Plan","result":"Failed","children":[
		{"name":"EdgeTests","nodeType":"Unit test bundle","result":"Failed","children":[
		{"name":"EdgeTests","nodeType":"Test Suite","result":"Failed","children":[` +
		strings.Join(cases, ",") + `]}]}]}]}`
}

// -retry-tests-on-failure: failed three times.
const alwaysFailsNode = `{"name":"testAlwaysFails()","nodeIdentifier":"EdgeTests/testAlwaysFails()","nodeType":"Test Case","result":"Failed","durationInSeconds":2,
	"children":[
	{"name":"First Run","nodeIdentifier":"1","nodeType":"Repetition","result":"Failed","durationInSeconds":1,"children":[{"name":"Edge.swift:20: failed - first try","nodeType":"Failure Message"}]},
	{"name":"Retry 1","nodeIdentifier":"2","nodeType":"Repetition","result":"Failed","durationInSeconds":2,"children":[{"name":"Edge.swift:20: failed - second try","nodeType":"Failure Message"}]},
	{"name":"Retry 2","nodeIdentifier":"3","nodeType":"Repetition","result":"Failed","durationInSeconds":3,"children":[{"name":"Edge.swift:20: failed - third try","nodeType":"Failure Message"}]}]}`

// -retry-tests-on-failure: failed, then passed. "duration" is kept here because
// it is a trap: xcresulttool translates it, so only durationInSeconds may be read.
const flakyNode = `{"name":"testFlaky()","nodeIdentifier":"EdgeTests/testFlaky()","nodeType":"Test Case","result":"Passed","durationInSeconds":0.5,
	"children":[
	{"name":"First Run","nodeIdentifier":"1","nodeType":"Repetition","result":"Failed","duration":"translated text","durationInSeconds":0.75,"children":[{"name":"Edge.swift:14: failed - fails on the first run","nodeType":"Failure Message"}]},
	{"name":"Retry 1","nodeIdentifier":"2","nodeType":"Repetition","result":"Passed","durationInSeconds":0.25}]}`

// -test-iterations 3 without a retry option: Xcode calls the test failed when
// any iteration failed, even though the last one passed.
const iteratedNode = `{"name":"testIterated()","nodeIdentifier":"EdgeTests/testIterated()","nodeType":"Test Case","result":"Failed","durationInSeconds":1,
	"children":[
	{"name":"Repetition 1","nodeIdentifier":"1","nodeType":"Repetition","result":"Failed","durationInSeconds":1,"children":[{"name":"Edge.swift:14: failed - fails on the first run","nodeType":"Failure Message"}]},
	{"name":"Repetition 2","nodeIdentifier":"2","nodeType":"Repetition","result":"Passed","durationInSeconds":1},
	{"name":"Repetition 3","nodeIdentifier":"3","nodeType":"Repetition","result":"Passed","durationInSeconds":1}]}`

const passesNode = `{"name":"testPasses()","nodeIdentifier":"EdgeTests/testPasses()","nodeType":"Test Case","result":"Passed","durationInSeconds":0.5}`

// A Swift Testing test with two failing arguments, each retried on its own: 2
// passes on its first retry, 4 on its second.
const parameterizedNode = `{"name":"parameterized(_:)","nodeIdentifier":"SwiftSuite/parameterized(_:)","nodeType":"Test Case","result":"Passed","durationInSeconds":1,
	"children":[
	{"name":"1","nodeType":"Arguments","result":"Passed"},
	{"name":"4","nodeType":"Arguments","result":"Passed","children":[
		{"name":"First Run","nodeIdentifier":"1","nodeType":"Repetition","result":"Failed","durationInSeconds":1,"children":[{"name":"n is 4","nodeType":"Failure Message"}]},
		{"name":"Retry 1","nodeIdentifier":"2","nodeType":"Repetition","result":"Failed","durationInSeconds":1,"children":[{"name":"n is still 4","nodeType":"Failure Message"}]},
		{"name":"Retry 2","nodeIdentifier":"3","nodeType":"Repetition","result":"Passed","durationInSeconds":1}]},
	{"name":"2","nodeType":"Arguments","result":"Passed","children":[
		{"name":"First Run","nodeIdentifier":"1","nodeType":"Repetition","result":"Failed","durationInSeconds":1,"children":[{"name":"n is 2","nodeType":"Failure Message"}]},
		{"name":"Retry 1","nodeIdentifier":"2","nodeType":"Repetition","result":"Passed","durationInSeconds":1}]}]}`

// A Swift Testing test with one failing argument, not retried.
const argumentFailsNode = `{"name":"argumentFails(_:)","nodeIdentifier":"SwiftSuite/argumentFails(_:)","nodeType":"Test Case","result":"Failed","durationInSeconds":1,
	"children":[
	{"name":"1","nodeType":"Arguments","result":"Passed"},
	{"name":"2","nodeType":"Arguments","result":"Failed","children":[{"name":"Expectation failed: n != 2","nodeType":"Failure Message"}]}]}`

func TestParseBundle_FailureText(t *testing.T) {
	newFakeXcrun(t, inPlan(alwaysFailsNode, flakyNode, iteratedNode, argumentFailsNode))
	_, cases := parseBundle(t)

	for id, want := range map[string]string{
		"EdgeTests/testAlwaysFails()":  "Edge.swift:20: failed - third try",
		"EdgeTests/testFlaky()":        "",
		"EdgeTests/testIterated()":     "Edge.swift:14: failed - fails on the first run",
		"SwiftSuite/argumentFails(_:)": "Expectation failed: n != 2",
	} {
		if got := cases[id].Error; got != want {
			t.Errorf("%s: Error = %q, want %q", id, got, want)
		}
	}
}

func TestParseBundle_AttemptsComeFromTheListing(t *testing.T) {
	fake := newFakeXcrun(t, inPlan(alwaysFailsNode, flakyNode, passesNode))
	suite, cases := parseBundle(t)

	always := cases["EdgeTests/testAlwaysFails()"]
	if len(always.Attempts) != 3 {
		t.Fatalf("attempts = %d, want 3", len(always.Attempts))
	}
	if got := always.Attempts[1]; got.Number != 2 || got.Status != domain.StatusFailed ||
		got.Duration != 2*time.Second || got.Message != "Edge.swift:20: failed - second try" {
		t.Errorf("second attempt = %+v", got)
	}
	if always.IsFlaky == nil || *always.IsFlaky {
		t.Error("a test that failed every time is not flaky")
	}

	flaky := cases["EdgeTests/testFlaky()"]
	if flaky.IsFlaky == nil || !*flaky.IsFlaky || flaky.RetryCount == nil || *flaky.RetryCount != 1 {
		t.Errorf("failed then passed: IsFlaky = %v, RetryCount = %v, want true and 1", flaky.IsFlaky, flaky.RetryCount)
	}

	once := cases["EdgeTests/testPasses()"]
	if once.Attempts != nil || once.RetryCount != nil || once.IsFlaky != nil {
		t.Errorf("a test that ran once must carry no retry history: %+v", once)
	}

	if suite.Flaky != 1 || suite.Retries != 3 {
		t.Errorf("suite Flaky = %d, Retries = %d, want 1 and 3", suite.Flaky, suite.Retries)
	}
	// Every attempt's time (6s + 1s) plus the test that ran once.
	if want := 7500 * time.Millisecond; suite.Duration != want {
		t.Errorf("suite Duration = %v, want %v", suite.Duration, want)
	}

	// One listing, one export, one activities call per test. A second call per
	// test doubled the time a large bundle takes and told us nothing new.
	if calls := fake.calls(t); len(calls) != 5 {
		t.Errorf("xcrun ran %d times, want 5:\n%s", len(calls), strings.Join(calls, "\n"))
	}
}

// Each argument is retried on its own, so the attempts line up by position:
// an attempt failed if any argument failed in it.
func TestParseBundle_ParameterizedAttemptsLineUp(t *testing.T) {
	newFakeXcrun(t, inPlan(parameterizedNode))
	_, cases := parseBundle(t)

	got := cases["SwiftSuite/parameterized(_:)"]
	statuses := make([]domain.Status, 0, len(got.Attempts))
	for _, a := range got.Attempts {
		statuses = append(statuses, a.Status)
	}
	want := []domain.Status{domain.StatusFailed, domain.StatusFailed, domain.StatusPassed}
	if fmt.Sprint(statuses) != fmt.Sprint(want) {
		t.Fatalf("attempts = %v, want %v", statuses, want)
	}
	if got.Attempts[0].Message != "n is 4\nn is 2" {
		t.Errorf("first attempt's message = %q, want both arguments' failures", got.Attempts[0].Message)
	}
	if got.Attempts[0].Duration != 2*time.Second || got.Attempts[2].Duration != time.Second {
		t.Errorf("durations = %v and %v, want both arguments' time, then one's", got.Attempts[0].Duration, got.Attempts[2].Duration)
	}
	if got.IsFlaky == nil || !*got.IsFlaky {
		t.Error("failed, failed, passed is flaky")
	}
}

func run(arguments, title string, failed bool) string {
	return runOn("device-1", arguments, title, failed)
}

func runOn(device, arguments, title string, failed bool) string {
	return fmt.Sprintf(`{"activities":[{"title":%q,"isAssociatedWithFailure":%t}],"arguments":[%s],
		"device":{"deviceId":%q},"testPlanConfiguration":{"configurationId":"1"}}`, title, failed, arguments, device)
}

func stepNames(c domain.Case) string {
	names := make([]string, 0, len(c.Steps))
	for _, s := range c.Steps {
		names = append(names, s.Name)
	}
	return strings.Join(names, ", ")
}

func TestParseBundle_StepsAreTheDecidingAttempts(t *testing.T) {
	fake := newFakeXcrun(t, inPlan(alwaysFailsNode, flakyNode, iteratedNode, parameterizedNode, passesNode))
	runs := func(r ...string) string { return `{"testRuns":[` + strings.Join(r, ",") + `]}` }
	fake.activities(t, "EdgeTests/testAlwaysFails()", runs(run("", "try 1", true), run("", "try 2", true), run("", "try 3", true)))
	fake.activities(t, "EdgeTests/testFlaky()", runs(run("", "red", true), run("", "green", false)))
	fake.activities(t, "EdgeTests/testIterated()", runs(
		`{"activities":[{"title":"red","childActivities":[{"title":"the failure","isAssociatedWithFailure":true}]}],"device":{"deviceId":"device-1"},"testPlanConfiguration":{"configurationId":"1"}}`,
		run("", "green", false), run("", "green again", false)))
	fake.activities(t, "EdgeTests/testPasses()", runs(runOn("phone", "", "on the phone", false), runOn("tablet", "", "on the tablet", false)))
	// xcresulttool does not sort these by argument.
	two, one := `{"value":"2"}`, `{"value":"1"}`
	fake.activities(t, "SwiftSuite/parameterized(_:)", runs(run(two, "two, red", true), run(one, "one", false), run(two, "two, green", false)))

	_, cases := parseBundle(t)
	for id, want := range map[string]string{
		"EdgeTests/testAlwaysFails()":  "try 3",
		"EdgeTests/testFlaky()":        "green",
		"EdgeTests/testIterated()":     "red, the failure",
		"EdgeTests/testPasses()":       "on the phone, on the tablet",
		"SwiftSuite/parameterized(_:)": "two, green, one",
	} {
		if got := stepNames(cases[id]); got != want {
			t.Errorf("%s: steps = %q, want %q", id, got, want)
		}
	}
}

// The activities are read several at a time; each must land on its own test.
func TestParseBundle_StepsStayWithTheirTest(t *testing.T) {
	const n = 40
	nodes := make([]string, n)
	for i := range nodes {
		nodes[i] = fmt.Sprintf(`{"name":"test%d()","nodeIdentifier":"Many/test%d()","nodeType":"Test Case","result":"Passed"}`, i, i)
	}
	fake := newFakeXcrun(t, inPlan(nodes...))
	for i := range nodes {
		fake.activities(t, fmt.Sprintf("Many/test%d()", i), `{"testRuns":[`+run("", fmt.Sprintf("step %d", i), false)+`]}`)
	}

	suite, _ := parseBundle(t)
	for i, c := range suite.Cases {
		if want := fmt.Sprintf("step %d", i); stepNames(c) != want {
			t.Errorf("%s: steps = %q, want %q", c.ID, stepNames(c), want)
		}
	}
}

// The server refuses a launch in which any test has more than 50 attachments,
// so a screenshot-heavy test must not lose the whole upload.
func TestParseBundle_KeepsAtMostFiftyAttachmentsPerTest(t *testing.T) {
	fake := newFakeXcrun(t, inPlan(alwaysFailsNode))
	entries := make([]string, 0, 60)
	add := func(i int, ext string, failure bool) {
		name := fmt.Sprintf("a%02d%s", i, ext)
		fake.write(t, "export/"+name, "x", 0o644)
		entries = append(entries, fmt.Sprintf(`{"exportedFileName":%q,"suggestedHumanReadableName":%q,"isAssociatedWithFailure":%t}`, name, name, failure))
	}
	for i := 0; i < 8; i++ {
		add(i, "", false) // Apple's own binary records: nobody can open these
	}
	for i := 8; i < 57; i++ {
		add(i, ".png", false)
	}
	add(57, ".txt", true)
	add(58, ".png", true)
	add(59, "", false)
	fake.write(t, "export/manifest.json", `[{"testIdentifier":"EdgeTests/testAlwaysFails()","attachments":[`+strings.Join(entries, ",")+`]}]`, 0o644)

	var cases map[string]domain.Case
	stderr := captureStderr(t, func() { _, cases = parseBundle(t) })

	got := cases["EdgeTests/testAlwaysFails()"].Attachments
	if len(got) != 50 {
		t.Fatalf("attachments = %d, want 50", len(got))
	}
	// The failure's files survive, in their place at the end; what is left out
	// is the unreadable records first, then the last ordinary screenshot.
	if got[0].Name != "a08.png" || got[48].Name != "a57.txt" || got[49].Name != "a58.png" {
		t.Errorf("kept %q … %q, %q; want a08.png … a57.txt, a58.png", got[0].Name, got[48].Name, got[49].Name)
	}
	if !strings.Contains(stderr, "10 attachment(s)") {
		t.Errorf("stderr = %q, want it to say 10 attachment(s) were left out", stderr)
	}
}

// Two test targets can hold the same Class/test(). xcresulttool then refuses the
// bare identifier, and one target's screenshots must not show up on the other.
func TestParseBundle_SameTestInTwoTargets(t *testing.T) {
	node := func(target string) string {
		return `{"name":"testSame()","nodeIdentifier":"SameTests/testSame()","nodeIdentifierURL":"test://com.apple.xcode/P/` + target +
			`/SameTests/testSame","nodeType":"Test Case","result":"Passed"}`
	}
	fake := newFakeXcrun(t, inPlan(node("ATests"), node("BTests")))
	entries := make([]string, 0, 2)
	for _, target := range []string{"ATests", "BTests"} {
		url := "test://com.apple.xcode/P/" + target + "/SameTests/testSame"
		fake.activities(t, url, `{"testRuns":[`+run("", "step in "+target, false)+`]}`)
		fake.write(t, "export/"+target+".png", "x", 0o644)
		entries = append(entries, fmt.Sprintf(`{"testIdentifier":"SameTests/testSame()","testIdentifierURL":%q,
			"attachments":[{"exportedFileName":"%s.png","suggestedHumanReadableName":"%s.png"}]}`, url, target, target))
	}
	fake.write(t, "export/manifest.json", "["+strings.Join(entries, ",")+"]", 0o644)

	suite, _ := parseBundle(t)
	for i, target := range []string{"ATests", "BTests"} {
		c := suite.Cases[i]
		if stepNames(c) != "step in "+target {
			t.Errorf("%s: steps = %q", target, stepNames(c))
		}
		if len(c.Attachments) != 1 || c.Attachments[0].Name != target+".png" {
			t.Errorf("%s: attachments = %+v, want only its own", target, c.Attachments)
		}
	}
}

// A recording is a video whatever its size: --upload-artifacts=video decides
// whether it is sent, so it is neither inlined nor called a trace.
func TestParseBundle_RecordingsAreVideos(t *testing.T) {
	fake := newFakeXcrun(t, inPlan(passesNode))
	fake.write(t, "export/rec.mp4", "a very short recording", 0o644)
	fake.write(t, "export/manifest.json", `[{"testIdentifier":"EdgeTests/testPasses()","attachments":[
		{"exportedFileName":"rec.mp4","suggestedHumanReadableName":"Screen Recording.mp4"}]}]`, 0o644)

	_, cases := parseBundle(t)
	atts := cases["EdgeTests/testPasses()"].Attachments
	if len(atts) != 1 {
		t.Fatalf("attachments = %d, want 1", len(atts))
	}
	if a := atts[0]; a.ArtifactKind != domain.ArtifactKindVideo || a.LocalPath == "" || a.Content != "" {
		t.Errorf("kind = %q, LocalPath set = %t, inlined = %t; want a video on disk", a.ArtifactKind, a.LocalPath != "", a.Content != "")
	}
}

// A test names its attachments, and the server refuses the whole launch over a
// name longer than 255 characters.
func TestParseBundle_LongAttachmentNameIsCut(t *testing.T) {
	fake := newFakeXcrun(t, inPlan(passesNode))
	fake.write(t, "export/a.txt", "x", 0o644)
	fake.write(t, "export/manifest.json", `[{"testIdentifier":"EdgeTests/testPasses()","attachments":[
		{"exportedFileName":"a.txt","suggestedHumanReadableName":"`+strings.Repeat("ü", 300)+`.txt"}]}]`, 0o644)

	_, cases := parseBundle(t)
	if got := cases["EdgeTests/testPasses()"].Attachments[0].Name; got != strings.Repeat("ü", 255) {
		t.Errorf("name has %d characters, want the first 255", len([]rune(got)))
	}
}

func TestParseBundle_UnreadableStepsWarnOnce(t *testing.T) {
	fake := newFakeXcrun(t, inPlan(alwaysFailsNode, flakyNode, passesNode))
	fake.write(t, "activities-fail", "", 0o644)

	var suite *domain.Suite
	stderr := captureStderr(t, func() { suite, _ = parseBundle(t) })

	if suite.TotalTests != 3 {
		t.Errorf("tests = %d, want all 3 without their steps", suite.TotalTests)
	}
	if n := strings.Count(stderr, "warning:"); n != 1 {
		t.Errorf("%d warnings, want 1 for the whole bundle:\n%s", n, stderr)
	}
	if !strings.Contains(stderr, "3 of 3 tests") || !strings.Contains(stderr, "activities are broken") {
		t.Errorf("stderr = %q, want the count and the tool's own reason", stderr)
	}
}

// Off a Mac, or on one without Xcode, the message has to say what to do instead.
func TestParseBundle_NoXcresulttool(t *testing.T) {
	tests := map[string]func(t *testing.T){
		"no xcrun at all (Linux)": func(t *testing.T) { t.Setenv("PATH", t.TempDir()) },
		"xcrun without Xcode": func(t *testing.T) {
			fake := newFakeXcrun(t, inPlan(passesNode))
			fake.write(t, "xcrun", "#!/bin/sh\necho 'xcrun: error: unable to find utility \"xcresulttool\", not a developer tool or in PATH' >&2\nexit 72\n", 0o755)
		},
	}
	for name, setUp := range tests {
		t.Run(name, func(t *testing.T) {
			bundle := bundleDir(t)
			setUp(t)
			_, err := New().ParsePath(bundle)
			if err == nil {
				t.Fatal("want an error")
			}
			for _, want := range []string{"Xcode", "xcresultparser -o junit", "--format xctest"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

// Any other failure keeps the tool's own words: the bundle may be damaged.
func TestParseBundle_ToolErrorIsPassedOn(t *testing.T) {
	fake := newFakeXcrun(t, inPlan(passesNode))
	fake.write(t, "xcrun", "#!/bin/sh\necho 'Error: the bundle is damaged' >&2\nexit 1\n", 0o755)
	_, err := New().ParsePath(bundleDir(t))
	if err == nil || !strings.Contains(err.Error(), "the bundle is damaged") || strings.Contains(err.Error(), "xcresultparser") {
		t.Errorf("err = %v, want the tool's own message and no advice to convert", err)
	}
}

func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	func() {
		defer func() { os.Stderr = old; _ = w.Close() }()
		f()
	}()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
