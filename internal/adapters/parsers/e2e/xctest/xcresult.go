package xctest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"qualflare-cli/internal/adapters/parsers/shared/toolrun"
	"qualflare-cli/internal/core/domain"
)

// xcresultTimeout bounds the whole extraction: the base test listing, one
// attachment export for the bundle, then an activities call per test. It stays
// below collect's default --timeout (120s), which keeps running while the
// bundle is read and also covers sending the report: one slow bundle then loses
// some steps and leaves time to send. Several slow ones can still use it up.
const xcresultTimeout = 90 * time.Second

// xcresultConcurrency bounds how many activities calls run at once. One at a
// time, a bundle with a thousand tests takes over a minute.
const xcresultConcurrency = 8

// testsResponse mirrors `xcresulttool get test-results tests`'s JSON output
// (schema version 0.1.0, verified against real output — see xcresult_test.go).
type testsResponse struct {
	TestNodes []testNode `json:"testNodes"`
}

type testNode struct {
	NodeIdentifier    string     `json:"nodeIdentifier"`
	URL               string     `json:"nodeIdentifierURL"`
	NodeType          string     `json:"nodeType"`
	Name              string     `json:"name"`
	DurationInSeconds float64    `json:"durationInSeconds"`
	Result            string     `json:"result"`
	Children          []testNode `json:"children"`
}

// activitiesResponse mirrors `xcresulttool get test-results activities`'s
// JSON output for one test (verified against real output).
type activitiesResponse struct {
	TestRuns []testRunActivities `json:"testRuns"`
}

// testRunActivities is one run of the test: one per device, test plan
// configuration and argument, and within those one per attempt, in order.
type testRunActivities struct {
	Activities []activityNode `json:"activities"`
	Arguments  []struct {
		Value string `json:"value"`
	} `json:"arguments"`
	Device struct {
		ID string `json:"deviceId"`
	} `json:"device"`
	Configuration struct {
		ID string `json:"configurationId"`
	} `json:"testPlanConfiguration"`
}

type activityNode struct {
	Title                   string         `json:"title"`
	IsAssociatedWithFailure bool           `json:"isAssociatedWithFailure"`
	ChildActivities         []activityNode `json:"childActivities"`
}

// parseXCResultBundle extracts a Suite from a .xcresult directory bundle via
// xcresulttool. The base test list is the ground truth — a failure to run
// or decode it is a hard error, since (unlike Maestro's JUnit XML fallback)
// there is no other source of case-level data for a bare .xcresult input.
// Per-test activity/step enrichment is best-effort: a test whose activities
// call fails or doesn't decode is left with no Steps rather than failing
// the whole parse.
func parseXCResultBundle(bundlePath string) (*domain.Suite, error) {
	ctx, cancel := context.WithTimeout(context.Background(), xcresultTimeout)
	defer cancel()

	out, err := toolrun.Run(ctx, "xcrun", "xcresulttool", "get", "test-results", "tests", "--path", bundlePath, "--compact")
	if err != nil {
		if xcresulttoolMissing(err) {
			return nil, errNoXcresulttool
		}
		return nil, fmt.Errorf("xcresulttool: %w", err)
	}

	var resp testsResponse
	if err := decodeXCResultJSON(out, &resp); err != nil {
		return nil, fmt.Errorf("xcresulttool: decode test list: %w", err)
	}

	nodes := testCaseNodes(resp.TestNodes)
	cases := make([]domain.Case, len(nodes))
	for i, n := range nodes {
		cases[i] = caseFromTestNode(n)
	}
	refs := testRefs(nodes)

	// One export for the whole bundle, before the per-test loop: it writes
	// every attachment and a manifest keyed by test, so doing it per test
	// would re-export the lot each time. Best-effort — a bundle with no
	// attachments, or an export that fails, still reports its cases.
	attachmentsByTest, err := exportAttachments(ctx, bundlePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: xctest: could not export attachments: %v; reporting without them\n", err)
	}

	leftOut := 0
	for i := range cases {
		atts, dropped := capAttachments(attachmentsByTest[refs[i]])
		cases[i].Attachments = atts
		leftOut += dropped
	}
	if leftOut > 0 {
		fmt.Fprintf(os.Stderr, "warning: xctest: left out %d attachment(s): a test can have at most %d\n", leftOut, maxCaseAttachments)
	}

	addSteps(ctx, bundlePath, cases, refs)

	suite := &domain.Suite{
		Name:      "XCTest Results",
		Category:  domain.FrameworkXCTest.GetCategory(),
		Timestamp: time.Now().UTC(),
		Cases:     cases,
	}
	for i := range cases {
		suite.Duration += totalDuration(&cases[i])
		if cases[i].RetryCount != nil {
			suite.Retries += *cases[i].RetryCount
		}
		if cases[i].IsFlaky != nil && *cases[i].IsFlaky {
			suite.Flaky++
		}
	}
	suite.RecomputeCounts()
	return suite, nil
}

// errNoXcresulttool names the way out as well as the cause. The conversion also
// needs Xcode, so it has to happen where the tests ran.
var errNoXcresulttool = errors.New("reading a .xcresult bundle needs xcresulttool, which comes with Xcode 16 or later on a Mac. " +
	"To upload from another machine, convert the bundle on the Mac that ran the tests " +
	"(xcresultparser -o junit TestResults.xcresult > junit.xml), then collect junit.xml with --format xctest")

// xcresulttoolMissing: there is no xcrun (not a Mac), or xcrun has no
// xcresulttool to run (no Xcode selected), which it reports with exit status 72.
func xcresulttoolMissing(err error) bool {
	var exit *exec.ExitError
	return errors.Is(err, exec.ErrNotFound) || (errors.As(err, &exit) && exit.ExitCode() == 72)
}

// addSteps reads every test's activities, several tests at a time. Best-effort:
// a test whose activities cannot be read keeps its case-level result, and one
// warning covers the bundle, since what fails for one test tends to fail for all.
func addSteps(ctx context.Context, bundlePath string, cases []domain.Case, refs []string) {
	errs := make([]error, len(cases))
	sem := make(chan struct{}, xcresultConcurrency)
	var wg sync.WaitGroup
	for i := range cases {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			cases[i].Steps, errs[i] = activitiesForTest(ctx, bundlePath, refs[i], didNotPass(cases[i].Status))
		}()
	}
	wg.Wait()

	failed := 0
	var first error
	for _, err := range errs {
		if err == nil {
			continue
		}
		if first == nil {
			first = err
		}
		failed++
	}
	if failed > 0 {
		fmt.Fprintf(os.Stderr, "warning: xctest: could not read the steps of %d of %d tests, reporting them without steps: %v\n", failed, len(cases), first)
	}
}

func activitiesForTest(ctx context.Context, bundlePath, testID string, failed bool) ([]domain.Step, error) {
	if testID == "" {
		return nil, nil
	}
	out, err := toolrun.Run(ctx, "xcrun", "xcresulttool", "get", "test-results", "activities", "--path", bundlePath, "--test-id", testID, "--compact")
	if err != nil {
		return nil, err
	}
	var resp activitiesResponse
	if err := decodeXCResultJSON(out, &resp); err != nil {
		return nil, err
	}
	return stepsFromActivities(decidingRuns(resp.TestRuns, failed)), nil
}

func decodeXCResultJSON(data []byte, v any) error {
	return json.Unmarshal(data, v)
}

// testCaseNodes walks the test tree looking for "Test Case" leaves — everything
// above them (Test Plan / Unit test bundle / Test Suite) is structural grouping,
// not a reportable case.
func testCaseNodes(nodes []testNode) []testNode {
	var found []testNode
	for _, n := range nodes {
		if n.NodeType == "Test Case" {
			found = append(found, n)
			continue
		}
		found = append(found, testCaseNodes(n.Children)...)
	}
	return found
}

// testRefs returns what to call each test when asking xcresulttool about it: the
// identifier, or the URL, which also names the test target, for an identifier
// that several targets share.
func testRefs(nodes []testNode) []string {
	count := make(map[string]int, len(nodes))
	for _, n := range nodes {
		count[n.NodeIdentifier]++
	}
	refs := make([]string, len(nodes))
	for i, n := range nodes {
		refs[i] = n.NodeIdentifier
		if count[n.NodeIdentifier] > 1 && n.URL != "" {
			refs[i] = n.URL
		}
	}
	return refs
}

func caseFromTestNode(n testNode) domain.Case {
	c := domain.Case{
		ID:       n.NodeIdentifier,
		Name:     n.NodeIdentifier,
		Status:   mapTestResult(n.Result),
		Duration: time.Duration(n.DurationInSeconds * float64(time.Second)),
	}
	if className, _, ok := strings.Cut(n.NodeIdentifier, "/"); ok {
		c.ClassName = className
	}

	if didNotPass(c.Status) {
		c.Error = strings.Join(failureMessages(n.Children), "\n")
	}
	if attempts := attemptsFromTestNode(n); len(attempts) > 0 {
		c.Attempts = attempts
		retries, flaky := retrySummary(attempts)
		c.RetryCount = &retries
		c.IsFlaky = &flaky
	}
	return c
}

func didNotPass(s domain.Status) bool {
	return s == domain.StatusFailed || s == domain.StatusError
}

// failureMessages collects a failed test's messages. They sit directly under
// the test, or lower when it ran more than once: under a device, a test plan
// configuration, an argument or a repetition. Of a list of repetitions only the
// last one that failed counts; the earlier ones are in the attempts. The last
// one of all will not do: with -test-iterations a test that failed once and
// then passed is still a failed test.
func failureMessages(nodes []testNode) []string {
	var messages, lastFailed []string
	for _, n := range nodes {
		switch n.NodeType {
		case "Failure Message":
			messages = append(messages, n.Name)
		case "Repetition":
			if m := failureMessages(n.Children); len(m) > 0 {
				lastFailed = m
			}
		default:
			messages = append(messages, failureMessages(n.Children)...)
		}
	}
	return append(messages, lastFailed...)
}

// mapTestResult maps xcresulttool's TestResult enum to domain.Status. An
// "Expected Failure" (XCTExpectFailure) failed exactly as predicted and does
// not fail the overall run, so it reads as passed. Anything unrecognized —
// "unknown", or a value a future xcresulttool schema version might add —
// fails closed as StatusError rather than silently passing.
func mapTestResult(result string) domain.Status {
	switch result {
	case "Passed", "Expected Failure":
		return domain.StatusPassed
	case "Failed":
		return domain.StatusFailed
	case "Skipped":
		return domain.StatusSkipped
	default:
		return domain.StatusError
	}
}

// decidingRuns keeps one run per device, configuration and argument: the last,
// which is the attempt the test's result comes from, as in the Playwright and
// Allure parsers. Every attempt's steps in one list would show failed steps in a
// test that passed. For a failed test a run without a failure does not replace
// one with a failure (see failureMessages on -test-iterations).
func decidingRuns(runs []testRunActivities, failed bool) []testRunActivities {
	var kept []testRunActivities
	position := make(map[string]int, len(runs))
	for _, run := range runs {
		key := fmt.Sprintf("%q %q %q", run.Device.ID, run.Configuration.ID, run.Arguments)
		i, seen := position[key]
		switch {
		case !seen:
			position[key] = len(kept)
			kept = append(kept, run)
		case failed && hasFailure(kept[i].Activities) && !hasFailure(run.Activities):
		default:
			kept[i] = run
		}
	}
	return kept
}

func hasFailure(activities []activityNode) bool {
	for _, a := range activities {
		if a.IsAssociatedWithFailure || hasFailure(a.ChildActivities) {
			return true
		}
	}
	return false
}

// stepsFromActivities flattens the activity tree into siblings (matching
// Playwright's existing convention for a nested step tree — domain.Step has
// no children of its own). isAssociatedWithFailure is the only per-activity
// signal xcresulttool provides, so status is necessarily two-state.
func stepsFromActivities(runs []testRunActivities) []domain.Step {
	steps := make([]domain.Step, 0, len(runs))
	for _, run := range runs {
		steps = append(steps, flattenActivities(run.Activities)...)
	}
	return steps
}

func flattenActivities(activities []activityNode) []domain.Step {
	steps := make([]domain.Step, 0, len(activities))
	for _, a := range activities {
		status := domain.StatusPassed
		if a.IsAssociatedWithFailure {
			status = domain.StatusFailed
		}
		steps = append(steps, domain.Step{Name: a.Title, Status: status})
		steps = append(steps, flattenActivities(a.ChildActivities)...)
	}
	return steps
}
