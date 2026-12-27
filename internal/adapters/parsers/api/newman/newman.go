package newman

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"time"

	"qualflare-cli/internal/adapters/parsers/base"
	"qualflare-cli/internal/core/domain"
)

// Parser parses Newman (Postman CLI) JSON output
type Parser struct{}

// Newman JSON structures. They hold only what is read here: a field that a report writes in
// another way than expected fails the whole report, also when nobody needs it. The averages in
// the timings are decimals and a collection's description is an object.
type Report struct {
	Collection Collection `json:"collection"`
	Run        Run        `json:"run"`
}

type Collection struct {
	Info  Info             `json:"info"`
	Items []CollectionItem `json:"item"`
}

type Info struct {
	Name string `json:"name"`
}

// CollectionItem is a request, or a folder when it has items itself.
type CollectionItem struct {
	Item
	Items []CollectionItem `json:"item"`
}

type Run struct {
	Stats      Stats       `json:"stats"`
	Timings    Timings     `json:"timings"`
	Executions []Execution `json:"executions"`
	Failures   []Failure   `json:"failures"`
}

type Stats struct {
	Assertions StatItem `json:"assertions"`
}

type StatItem struct {
	Total int `json:"total"`
}

type Timings struct {
	Started   int64 `json:"started"`
	Completed int64 `json:"completed"`
}

type Execution struct {
	Cursor     Cursor      `json:"cursor"`
	Item       Item        `json:"item"`
	Request    Request     `json:"request"`
	Response   Response    `json:"response"`
	Assertions []Assertion `json:"assertions"`
}

// Cursor is where in the run something happened. Ref is one execution of a request, so it
// differs between the rounds of a run.
type Cursor struct {
	Ref string `json:"ref"`
}

type Item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Request struct {
	Method string `json:"method"`
}

type Response struct {
	Code         int `json:"code"`
	ResponseTime int `json:"responseTime"`
}

type Assertion struct {
	Assertion string `json:"assertion"`
	Skipped   bool   `json:"skipped"`
	Error     *Error `json:"error,omitempty"`
}

type Failure struct {
	Error  Error  `json:"error"`
	Source Item   `json:"source"`
	Cursor Cursor `json:"cursor"`
}

type Error struct {
	Message string `json:"message"`
	Stack   string `json:"stack"`
}

// New creates a new Newman parser
func New() *Parser {
	return &Parser{}
}

// Parse parses Newman JSON content
func (p *Parser) Parse(reader io.Reader) (*domain.Suite, error) {
	var report Report
	decoder := json.NewDecoder(reader)

	if err := decoder.Decode(&report); err != nil {
		return nil, err
	}

	duration := time.Duration(0)
	if report.Run.Timings.Completed > 0 && report.Run.Timings.Started > 0 {
		duration = time.Duration(report.Run.Timings.Completed-report.Run.Timings.Started) * time.Millisecond
	}

	suite := &domain.Suite{
		Name:      base.CoalesceString(report.Collection.Info.Name, "Newman Test Results"),
		Category:  domain.FrameworkNewman.GetCategory(),
		Duration:  duration,
		Timestamp: time.UnixMilli(report.Run.Timings.Started),
		// Assertions is the assertion-level total from the stats header; unlike the
		// pass/fail counters it is orthogonal to case status, so it stays as-is.
		Assertions: report.Run.Stats.Assertions.Total,
		Cases:      make([]domain.Case, 0),
	}

	// Failures by the execution they belong to. By the request when the report does not say, and
	// when it does not have that execution: with --bail, a failing pre-request script ends the
	// run before the request.
	executed := make(map[string]bool, len(report.Run.Executions))
	for _, exec := range report.Run.Executions {
		executed[exec.Cursor.Ref] = true
	}
	failureMap := make(map[string][]Failure)
	for _, f := range report.Run.Failures {
		key := f.Source.ID
		if f.Cursor.Ref != "" && executed[f.Cursor.Ref] {
			key = f.Cursor.Ref
		}
		failureMap[key] = append(failureMap[key], f)
	}

	fullTitles := make(map[string]string)
	addFullTitles(fullTitles, "", report.Collection.Items)

	// Process executions
	for _, exec := range report.Run.Executions {
		testCase := p.convertExecution(exec, failureMap)
		if title, ok := fullTitles[exec.Item.ID]; ok {
			testCase.Properties["fullTitle"] = title
		}
		suite.Cases = append(suite.Cases, testCase)
	}

	// Counters (rule 3): derive Passed/Failed/Skipped/Errors and TotalTests from
	// the per-request case statuses rather than the assertion-level stats header,
	// so the suite totals can never disagree with the cases (the source of truth
	// the server recomputes from). Assertions is left as set above.
	suite.RecomputeCounts()

	return suite, nil
}

// titleSeparator joins the folders and the name of a request, as the server names test cases.
const titleSeparator = " › "

// addFullTitles adds the full title of every request in items by its id: the names of the
// folders around it, given as parents, and its own. The server names the test case after it,
// because requests in different folders often have the same name. A request outside any folder
// gets one too, which tells the server that it has no folder.
func addFullTitles(titles map[string]string, parents string, items []CollectionItem) {
	for _, item := range items {
		title := parents + item.Name
		if item.ID != "" {
			titles[item.ID] = title
		}
		addFullTitles(titles, title+titleSeparator, item.Items)
	}
}

// convertExecution converts a Newman execution to domain.Case
func (p *Parser) convertExecution(exec Execution, failureMap map[string][]Failure) domain.Case {
	testCase := domain.Case{
		ID:       exec.Item.ID,
		Name:     exec.Item.Name,
		Duration: time.Duration(exec.Response.ResponseTime) * time.Millisecond,
	}

	allPassed, anyRan, errorMsgs := evaluateAssertions(exec.Assertions)

	// The run-level failure map is a second source of failures, keyed by execution or by
	// item ID. The key being present is what marks the request failed, even with no messages.
	keys := []string{exec.Item.ID}
	if exec.Cursor.Ref != "" {
		keys = append(keys, exec.Cursor.Ref)
	}
	var stackTrace string
	for _, key := range keys {
		failures, ok := failureMap[key]
		if !ok {
			continue
		}
		allPassed = false
		for _, f := range failures {
			errorMsgs = append(errorMsgs, f.Error.Message)
			if stackTrace == "" {
				stackTrace = f.Error.Stack
			}
		}
	}

	switch {
	case !allPassed:
		testCase.Status = domain.StatusFailed
		if len(errorMsgs) > 0 {
			testCase.Error = domain.FormatError(errorMsgs[0], stackTrace, "")
		}
	case len(exec.Assertions) > 0 && !anyRan:
		// BUG-06: assertions were present but every one was skipped, so the request
		// was never actually verified — mark it skipped instead of passing it. A
		// request with genuinely zero assertions still falls through to passed.
		testCase.Status = domain.StatusSkipped
	default:
		testCase.Status = domain.StatusPassed
	}

	// Add properties
	testCase.Properties = map[string]string{
		"method":       exec.Request.Method,
		"responseCode": strconv.Itoa(exec.Response.Code),
		"responseTime": fmt.Sprintf("%dms", exec.Response.ResponseTime),
	}

	testCase.Steps = convertAssertionSteps(exec.Assertions)

	return testCase
}

// convertAssertionSteps maps each assertion to a Step, in execution order —
// the assertion text itself is descriptive enough on its own (matching how
// cucumber/playwright build Step.Name without prefixing the parent case's
// name back onto it).
func convertAssertionSteps(assertions []Assertion) []domain.Step {
	if len(assertions) == 0 {
		return nil
	}
	steps := make([]domain.Step, len(assertions))
	for i, a := range assertions {
		step := domain.Step{Name: a.Assertion, Status: domain.StatusPassed}
		switch {
		case a.Skipped:
			step.Status = domain.StatusSkipped
		case a.Error != nil:
			step.Status = domain.StatusFailed
			step.Error = a.Error.Message
		}
		steps[i] = step
	}
	return steps
}

// evaluateAssertions summarises a request's assertions: whether none failed, whether any
// actually ran, and the messages the failures carried.
//
// BUG-06: anyRan tracks NON-skipped assertions specifically. The original flag was only
// ever set inside this loop, which made the later "all skipped" guard unreachable and let
// a request whose assertions were every one skipped fall through to passed.
func evaluateAssertions(assertions []Assertion) (allPassed, anyRan bool, errorMsgs []string) {
	allPassed = true
	for _, assertion := range assertions {
		if assertion.Skipped {
			continue
		}
		anyRan = true
		if assertion.Error != nil {
			allPassed = false
			errorMsgs = append(errorMsgs, assertion.Error.Message)
		}
	}
	return allPassed, anyRan, errorMsgs
}

// GetFramework returns the framework type
func (p *Parser) GetFramework() domain.Framework {
	return domain.FrameworkNewman
}

// SupportedFileExtensions returns supported file extensions
func (p *Parser) SupportedFileExtensions() []string {
	return []string{".json"}
}
