// Package launchreport writes a launch as a short Markdown report, for the summary
// page of a CI run or a comment on a pull request.
package launchreport

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

const (
	// MaxTests is how many failed tests the report names; the launch has the rest.
	MaxTests = 10
	// maxNameRunes cuts one long test or browser name.
	maxNameRunes = 160
	// maxBrowsers keeps the report far below the 65,536 characters a GitHub comment may have.
	maxBrowsers = 10
	shortCommit = 7
)

// Launch is the part of the API's launch the report uses.
type Launch struct {
	Seq          int64  `json:"seq"`
	URL          string `json:"url"`
	Branch       string `json:"branch"`
	Commit       string `json:"commit"`
	TotalCount   int64  `json:"totalCount"`
	PassedCount  int64  `json:"passedCount"`
	FailedCount  int64  `json:"failedCount"`
	ErrorCount   int64  `json:"errorCount"`
	TimeoutCount int64  `json:"timeoutCount"`
	AbortedCount int64  `json:"abortedCount"`
	SkippedCount int64  `json:"skippedCount"`
	FlakyCount   int64  `json:"flakyCount"`
}

// Failing is how many results failed, whatever the reason.
func (l Launch) Failing() int64 {
	return l.FailedCount + l.ErrorCount + l.TimeoutCount + l.AbortedCount
}

// Failure is one failed result: a test that failed in two browsers is two of them.
// The error text is left out on purpose. It may hold a secret, and GitHub masks secrets
// in logs but not in comments.
type Failure struct {
	CaseSeq    int64    `json:"caseSeq"`
	CaseRunSeq int64    `json:"caseRunSeq"`
	SuiteName  string   `json:"suiteName"`
	CaseName   string   `json:"caseName"`
	Browser    string   `json:"browser"`
	PassedIn   []string `json:"passedIn"`
	History    *History `json:"history"`
}

// History is how the test did before on the branch the launch is compared with, in the same
// browser: nil when the launch was not compared.
type History struct {
	LastStatus string `json:"lastStatus"`
	Results    int    `json:"results"`
	Failed     int    `json:"failed"`
	Flaky      int    `json:"flaky"`
}

// verdict says whether a failure is new. The order is the order of the table's rows: what the
// reader should look at comes first.
type verdict int

const (
	isNew     verdict = iota // it passed every time
	noResult                 // it never ran there, so nothing is known
	unstable                 // it passed the last time, but failed or was flaky before
	alsoFails                // it failed the last time
)

func (h *History) verdict() verdict {
	switch {
	case h == nil || h.Results == 0:
		return noResult
	case h.LastStatus != "passed":
		return alsoFails
	case h.Failed > 0 || h.Flaky > 0:
		return unstable
	}
	return isNew
}

func (h *History) String() string {
	switch h.verdict() {
	case isNew:
		return "**passed: new**"
	case alsoFails:
		return "also fails"
	case unstable:
		if h.Failed > 0 {
			return fmt.Sprintf("failed %d of the last %d", h.Failed, h.Results)
		}
		return fmt.Sprintf("flaky in %d of the last %d", h.Flaky, h.Results)
	}
	return "no result yet"
}

// failedTest is one test with every browser it failed in.
type failedTest struct {
	name string
	// url opens the failed result that decides the verdict, "" when there is no address.
	url      string
	failedIn []string
	passedIn []string
	results  int64
	verdict  verdict
	// before is each failed browser's History, the browser's name in front ("" when unknown).
	before []browserHistory
}

type browserHistory struct{ browser, history string }

// Markdown is the report. commit overrides the launch's own commit when it is not "". branch
// is the one the failures' History is about.
func Markdown(l Launch, failures []Failure, commit, branch string) string {
	if commit == "" {
		commit = l.Commit
	}
	if !compared(failures) {
		branch = ""
	}
	failing := l.Failing()

	var b strings.Builder
	fmt.Fprintf(&b, "%s**Qualflare: %s%s**", mark(l), headline(l), newFailures(l, failures, branch))
	if counts := counts(l); counts != "" {
		b.WriteString(" · " + counts)
	}
	if commit != "" {
		runes := []rune(commit)
		b.WriteString(" · commit " + Code(string(runes[:min(len(runes), shortCommit)])))
	}
	b.WriteString(" · " + launchLink(l) + "\n")
	tests := group(l, failures)
	if branch != "" {
		slices.SortStableFunc(tests, func(a, b failedTest) int { return int(a.verdict - b.verdict) })
	}
	if failing > 0 && len(tests) > 0 {
		b.WriteString("\n")
		writeTable(&b, tests[:min(len(tests), MaxTests)], branch)
		shown := int64(0)
		for _, t := range tests[:min(len(tests), MaxTests)] {
			shown += t.results
		}
		if more := failing - shown; more > 0 {
			fmt.Fprintf(&b, "\nand %s\n", plural(more, "more failure"))
		}
	}
	return b.String()
}

// compared is whether any of the tests has a result on the other branch. Without one, saying
// "no result yet" for every test would be noise.
func compared(failures []Failure) bool {
	return slices.ContainsFunc(failures, func(f Failure) bool { return f.History != nil && f.History.Results > 0 })
}

// newFailures is the part of the headline about new failures. It is "" when they can't be
// counted, because not every failure was read. "none new" needs every test to fail on the
// other branch too: a test without a result there may well be one this change broke.
func newFailures(l Launch, failures []Failure, branch string) string {
	if branch == "" || int64(len(failures)) < l.Failing() {
		return ""
	}
	count := map[verdict]int{}
	for _, f := range failures {
		count[f.History.verdict()]++
	}
	switch {
	case count[isNew] > 0:
		return fmt.Sprintf(", %d new", count[isNew])
	case count[alsoFails] == len(failures):
		return ", none new"
	}
	return ""
}

// mark lets the reader see the outcome before reading. Without a test there is none.
func mark(l Launch) string {
	switch {
	case l.Failing() > 0:
		return "❌ "
	case l.TotalCount > 0:
		return "✅ "
	}
	return ""
}

func headline(l Launch) string {
	switch failing := l.Failing(); {
	case l.TotalCount == 0:
		return "no tests in this launch"
	case failing > 0:
		return fmt.Sprintf("%d of %s failed", failing, plural(l.TotalCount, "test"))
	case l.PassedCount == l.TotalCount:
		return plural(l.TotalCount, "test") + " passed"
	default:
		return "no test failed"
	}
}

func counts(l Launch) string {
	var counts []string
	// "48 tests passed" needs no "48 passed" after it.
	if l.PassedCount != l.TotalCount {
		counts = append(counts, fmt.Sprintf("%d passed", l.PassedCount))
	}
	if l.SkippedCount > 0 {
		counts = append(counts, fmt.Sprintf("%d skipped", l.SkippedCount))
	}
	if l.FlakyCount > 0 {
		counts = append(counts, fmt.Sprintf("%d flaky", l.FlakyCount))
	}
	return strings.Join(counts, ", ")
}

func plural(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func launchLink(l Launch) string {
	if !linkable(l.URL) {
		return fmt.Sprintf("launch #%d", l.Seq)
	}
	return Link(fmt.Sprintf("Open launch #%d", l.Seq), l.URL)
}

// resultURL opens one result of the launch in the app, "" when the launch's own address isn't
// the app's: the API sends no address for a result.
func resultURL(l Launch, caseRunSeq int64) string {
	page, ok := strings.CutSuffix(l.URL, fmt.Sprintf("?p=launch&p.seq=%d", l.Seq))
	if !ok || caseRunSeq <= 0 {
		return ""
	}
	return fmt.Sprintf("%s?p=case-run&p.seq=%d&p.launch=%d", page, caseRunSeq, l.Seq)
}

// Link is text alone when the address is none, or could end the link early.
func Link(text, address string) string {
	if !linkable(address) {
		return text
	}
	return "[" + text + "](" + address + ")"
}

func linkable(address string) bool {
	u, err := url.Parse(address)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && !strings.ContainsAny(address, " |<>()\\\r\n\t")
}

// group joins the results of one test, in the order the tests first appear.
func group(l Launch, failures []Failure) []failedTest {
	type key struct {
		seq         int64
		suite, name string
	}
	at := map[key]int{}
	var tests []failedTest
	for _, f := range failures {
		k := key{f.CaseSeq, f.SuiteName, f.CaseName}
		i, seen := at[k]
		if !seen {
			i = len(tests)
			at[k] = i
			tests = append(tests, failedTest{name: testName(f), passedIn: f.PassedIn, verdict: alsoFails})
		}
		tests[i].results++
		if v := f.History.verdict(); tests[i].results == 1 || v < tests[i].verdict {
			tests[i].verdict, tests[i].url = v, resultURL(l, f.CaseRunSeq)
		}
		if h := (browserHistory{f.Browser, f.History.String()}); !slices.Contains(tests[i].before, h) {
			tests[i].before = append(tests[i].before, h)
		}
		if f.Browser != "" && !contains(tests[i].failedIn, f.Browser) {
			tests[i].failedIn = append(tests[i].failedIn, f.Browser)
		}
	}
	return tests
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// fillerSuites are the names the parsers give the suite of a report that has none. They say
// nothing about the test.
var fillerSuites = map[string]bool{
	"CTRF Test Results": true, "Cucumber Features": true, "Cypress Test Results": true, "Empty Suite": true,
	"Flutter Tests": true, "Go Tests": true, "JUnit Test Results": true, "Jest Test Results": true,
	"Karate Test Results": true, "Mocha Test Results": true, "Newman Test Results": true,
	"PHPUnit Test Results": true, "Playwright Test Results": true, "Qualflare Test Results": true,
	"RSpec Test Results": true, "Selenium Test Results": true, "TestCafe Test Results": true, "XCTest Results": true,
}

func testName(f Failure) string {
	if f.SuiteName == "" || fillerSuites[f.SuiteName] || f.CaseName == f.SuiteName || strings.HasPrefix(f.CaseName, f.SuiteName+" › ") {
		return f.CaseName
	}
	return f.SuiteName + " › " + f.CaseName
}

// writeTable lists the tests. The columns about browsers and about the other branch are there
// only when they have something to say.
func writeTable(b *strings.Builder, tests []failedTest, branch string) {
	browsers := false
	for _, t := range tests {
		browsers = browsers || len(t.failedIn) > 0
	}
	if !browsers && branch == "" {
		for _, t := range tests {
			fmt.Fprintf(b, "- %s\n", Link(Code(t.name), t.url))
		}
		return
	}
	header := []string{"Failed test"}
	if browsers {
		header = append(header, "Failed in", "Passed in")
	}
	if branch != "" {
		header = append(header, "On "+Code(branch))
	}
	writeRow(b, header)
	b.WriteString("|" + strings.Repeat("---|", len(header)) + "\n")
	for _, t := range tests {
		// A browser can be in both lists when a test ran twice in it: it failed there.
		var passed []string
		for _, p := range t.passedIn {
			if !contains(t.failedIn, p) {
				passed = append(passed, p)
			}
		}
		// Nothing in a code span can end the link around it.
		row := []string{Link(Code(t.name), t.url)}
		if browsers {
			row = append(row, codeList(t.failedIn), codeList(passed))
		}
		if branch != "" {
			row = append(row, t.beforeCell())
		}
		writeRow(b, row)
	}
}

func writeRow(b *strings.Builder, cells []string) {
	b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
}

// beforeCell is the test's history once when it is the same in every browser it failed in,
// and otherwise once per browser.
func (t failedTest) beforeCell() string {
	same := !slices.ContainsFunc(t.before, func(h browserHistory) bool { return h.history != t.before[0].history })
	if same {
		return t.before[0].history
	}
	var out []string
	for _, h := range t.before[:min(len(t.before), maxBrowsers)] {
		if h.browser == "" {
			out = append(out, h.history)
			continue
		}
		out = append(out, Code(h.browser)+" "+h.history)
	}
	if more := len(t.before) - maxBrowsers; more > 0 {
		out = append(out, fmt.Sprintf("%d more", more))
	}
	return strings.Join(out, ", ")
}

func codeList(names []string) string {
	if len(names) == 0 {
		return "–"
	}
	out := make([]string, 0, maxBrowsers+1)
	for _, n := range names[:min(len(names), maxBrowsers)] {
		out = append(out, Code(n))
	}
	if more := len(names) - maxBrowsers; more > 0 {
		out = append(out, fmt.Sprintf("%d more", more))
	}
	return strings.Join(out, ", ")
}

// Code puts text that came from a test run into a Markdown code span, where GitHub makes
// nothing of it: no link, picture, HTML or @mention. A test name is written by whoever opened
// the pull request, so it is not trusted.
//
// "|" is replaced, not escaped: in a table "\|" ends the cell after all when the name puts a
// backslash before it, and the rest of the name would then be outside the code span.
func Code(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '|':
			return '│'
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), r == unicode.ReplacementChar, unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if runes := []rune(s); len(runes) > maxNameRunes {
		s = string(runes[:maxNameRunes-1]) + "…"
	}
	if s == "" {
		return "(no name)"
	}
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if longest > 0 {
		return fence + " " + s + " " + fence
	}
	return fence + s + fence
}
