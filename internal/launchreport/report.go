// Package launchreport writes a launch as a short Markdown report, for the summary
// page of a CI run or a comment on a pull request.
package launchreport

import (
	"fmt"
	"net/url"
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
	CaseSeq   int64    `json:"caseSeq"`
	SuiteName string   `json:"suiteName"`
	CaseName  string   `json:"caseName"`
	Browser   string   `json:"browser"`
	PassedIn  []string `json:"passedIn"`
}

// failedTest is one test with every browser it failed in.
type failedTest struct {
	name     string
	failedIn []string
	passedIn []string
	results  int64
}

// Markdown is the report. commit overrides the launch's own commit when it is not "".
func Markdown(l Launch, failures []Failure, commit string) string {
	if commit == "" {
		commit = l.Commit
	}
	failing := l.Failing()

	var b strings.Builder
	fmt.Fprintf(&b, "**Qualflare: %s** · %s\n", headline(l), launchLink(l))
	tests := group(failures)
	if failing > 0 && len(tests) > 0 {
		b.WriteString("\n")
		writeTable(&b, tests[:min(len(tests), MaxTests)])
		shown := int64(0)
		for _, t := range tests[:min(len(tests), MaxTests)] {
			shown += t.results
		}
		if more := failing - shown; more > 0 {
			fmt.Fprintf(&b, "\nand %s\n", plural(more, "more failure"))
		}
	}
	if details := details(l, commit); details != "" {
		b.WriteString("\n" + details + "\n")
	}
	return b.String()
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

func details(l Launch, commit string) string {
	var counts []string
	// "48 tests passed" needs no second line saying 48 passed.
	if l.PassedCount != l.TotalCount {
		counts = append(counts, fmt.Sprintf("%d passed", l.PassedCount))
	}
	if l.SkippedCount > 0 {
		counts = append(counts, fmt.Sprintf("%d skipped", l.SkippedCount))
	}
	if l.FlakyCount > 0 {
		counts = append(counts, fmt.Sprintf("%d flaky", l.FlakyCount))
	}
	var parts []string
	if len(counts) > 0 {
		parts = append(parts, strings.Join(counts, ", "))
	}
	if commit != "" {
		runes := []rune(commit)
		parts = append(parts, "commit "+Code(string(runes[:min(len(runes), shortCommit)])))
	}
	return strings.Join(parts, " · ")
}

func plural(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func launchLink(l Launch) string {
	u, err := url.Parse(l.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(l.URL, " <>()\\\r\n\t") {
		return fmt.Sprintf("launch #%d", l.Seq)
	}
	return fmt.Sprintf("[Open launch #%d](%s)", l.Seq, l.URL)
}

// group joins the results of one test, in the order the tests first appear.
func group(failures []Failure) []failedTest {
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
			tests = append(tests, failedTest{name: testName(f), passedIn: f.PassedIn})
		}
		tests[i].results++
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

func testName(f Failure) string {
	if f.SuiteName == "" || f.CaseName == f.SuiteName || strings.HasPrefix(f.CaseName, f.SuiteName+" › ") {
		return f.CaseName
	}
	return f.SuiteName + " › " + f.CaseName
}

func writeTable(b *strings.Builder, tests []failedTest) {
	browsers := false
	for _, t := range tests {
		browsers = browsers || len(t.failedIn) > 0
	}
	if !browsers {
		for _, t := range tests {
			fmt.Fprintf(b, "- %s\n", Code(t.name))
		}
		return
	}
	b.WriteString("| Failed test | Failed in | Passed in |\n|---|---|---|\n")
	for _, t := range tests {
		// A browser can be in both lists when a test ran twice in it: it failed there.
		var passed []string
		for _, p := range t.passedIn {
			if !contains(t.failedIn, p) {
				passed = append(passed, p)
			}
		}
		fmt.Fprintf(b, "| %s | %s | %s |\n", Code(t.name), codeList(t.failedIn), codeList(passed))
	}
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
