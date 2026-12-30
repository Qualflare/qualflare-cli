package launchreport

import (
	"fmt"
	"strings"
	"testing"
)

const link = "https://app.example.com/project/acme/launches?p=launch&p.seq=88"

func TestMarkdown_FailedTestsWithBrowsers(t *testing.T) {
	got := Markdown(
		Launch{Seq: 88, URL: link, Commit: "1a2b3c4d5e6f", TotalCount: 48, PassedCount: 44, FailedCount: 2, TimeoutCount: 1, SkippedCount: 1, FlakyCount: 1},
		[]Failure{
			{CaseSeq: 1, SuiteName: "cart.spec.ts", CaseName: "applies a coupon", Browser: "webkit", PassedIn: []string{"chromium", "firefox"}},
			{CaseSeq: 2, SuiteName: "cart.spec.ts", CaseName: "keeps the total", Browser: "firefox", PassedIn: []string{"chromium"}},
			{CaseSeq: 2, SuiteName: "cart.spec.ts", CaseName: "keeps the total", Browser: "webkit", PassedIn: []string{"chromium"}},
		}, "", "main")
	want := "**Qualflare: 3 of 48 tests failed** · [Open launch #88](" + link + ")\n" +
		"\n| Failed test | Failed in | Passed in |\n|---|---|---|\n" +
		"| `cart.spec.ts › applies a coupon` | `webkit` | `chromium`, `firefox` |\n" +
		"| `cart.spec.ts › keeps the total` | `firefox`, `webkit` | `chromium` |\n" +
		"\n44 passed, 1 skipped, 1 flaky · commit `1a2b3c4`\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarkdown_Headlines(t *testing.T) {
	for name, tc := range map[string]struct {
		launch Launch
		want   string
	}{
		"all passed":  {Launch{Seq: 1, URL: link, TotalCount: 48, PassedCount: 48}, "**Qualflare: 48 tests passed** · [Open launch #1](" + link + ")\n"},
		"one test":    {Launch{Seq: 1, URL: link, TotalCount: 1, PassedCount: 1}, "**Qualflare: 1 test passed** · [Open launch #1](" + link + ")\n"},
		"skipped":     {Launch{Seq: 1, URL: link, TotalCount: 3, PassedCount: 2, SkippedCount: 1}, "**Qualflare: no test failed** · [Open launch #1](" + link + ")\n\n2 passed, 1 skipped\n"},
		"empty":       {Launch{Seq: 1, URL: link}, "**Qualflare: no tests in this launch** · [Open launch #1](" + link + ")\n"},
		"no link":     {Launch{Seq: 1, TotalCount: 1, PassedCount: 1}, "**Qualflare: 1 test passed** · launch #1\n"},
		"unsafe link": {Launch{Seq: 1, URL: "https://x.example/) [a](b", TotalCount: 1, PassedCount: 1}, "**Qualflare: 1 test passed** · launch #1\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Markdown(tc.launch, nil, "", "main"); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The list ends at MaxTests, and the rest is counted in results, as the headline is.
func TestMarkdown_ManyFailuresWithoutBrowsers(t *testing.T) {
	failures := make([]Failure, 0, 20)
	for i := range 20 {
		failures = append(failures, Failure{CaseSeq: int64(i), CaseName: fmt.Sprintf("test %d", i)})
	}
	got := Markdown(Launch{Seq: 1, TotalCount: 30, FailedCount: 24, PassedCount: 6}, failures, "abcdef0123", "")
	if n := strings.Count(got, "\n- `test "); n != MaxTests {
		t.Errorf("%d tests named, want %d", n, MaxTests)
	}
	for _, want := range []string{"\nand 14 more failures\n", "commit `abcdef0`"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Failed in") {
		t.Errorf("a browser column without browsers:\n%s", got)
	}
}

// A test name is written by whoever opened the pull request. Outside the code spans, the
// report must hold nothing of it.
func TestCode_KeepsNamesInsideTheSpan(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                      "`plain`",
		"@everyone ![x](http://a.b)": "`@everyone ![x](http://a.b)`",
		"<img src=x>":                "`<img src=x>`",
		"a|b":                        "`a│b`",
		`a\|b`:                       "`a\\│b`",
		"two\nlines\r\n| x":          "`two lines │ x`",
		"has `code` in it":           "`` has `code` in it ``",
		"``` fence":                  "```` ``` fence ````",
		"\x1b[31mred\x00":            "`[31mred`",
		"evil\u202egnp.exe":          "`evilgnp.exe`",
		" \t ":                       "(no name)",
	} {
		if got := Code(in); got != want {
			t.Errorf("Code(%q) = %q, want %q", in, got, want)
		}
	}
	long := Code(strings.Repeat("é", 500))
	if n := len([]rune(long)); n != maxNameRunes+2 || !strings.HasSuffix(long, "…`") {
		t.Errorf("a long name has %d characters: %s", n, long)
	}
}

func TestMarkdown_SuiteName(t *testing.T) {
	for _, tc := range []struct{ suite, name, want string }{
		{"cart", "adds", "`cart › adds`"},
		{"cart", "cart › adds", "`cart › adds`"},
		{"cart", "cartoon renders", "`cart › cartoon renders`"},
		{"a", "applies coupon", "`a › applies coupon`"},
		{"adds", "adds", "`adds`"},
		{"", "adds", "`adds`"},
	} {
		got := Markdown(Launch{Seq: 1, TotalCount: 1, FailedCount: 1}, []Failure{{SuiteName: tc.suite, CaseName: tc.name}}, "", "")
		if !strings.Contains(got, "- "+tc.want+"\n") {
			t.Errorf("suite %q, test %q: want %s in\n%s", tc.suite, tc.name, tc.want, got)
		}
	}
}

// The largest report still fits in a GitHub comment.
func TestMarkdown_FitsInAComment(t *testing.T) {
	long := strings.Repeat("x", 500)
	failures := make([]Failure, 0, 400)
	for i := range 400 {
		passed := make([]string, 0, 30)
		for p := range 30 {
			passed = append(passed, fmt.Sprintf("p%d %s", p, long))
		}
		failures = append(failures, Failure{CaseSeq: int64(i % 10), CaseName: long, Browser: fmt.Sprintf("b%d %s", i, long), PassedIn: passed})
	}
	got := Markdown(Launch{Seq: 1, TotalCount: 400, FailedCount: 400}, failures, "", "")
	if n := len([]rune(got)); n > 60000 || !strings.Contains(got, "30 more") {
		t.Errorf("%d characters", n)
	}
}

func history(last string, results, failed, flaky int) *History {
	return &History{LastStatus: last, Results: results, Failed: failed, Flaky: flaky}
}

func TestMarkdown_ComparedWithABranch(t *testing.T) {
	got := Markdown(
		Launch{Seq: 88, URL: link, TotalCount: 48, PassedCount: 42, FailedCount: 6},
		[]Failure{
			{CaseSeq: 1, CaseName: "remembers the user", Browser: "webkit", History: history("failed", 10, 4, 0)},
			{CaseSeq: 2, CaseName: "pays by card", Browser: "chromium", History: history("passed", 10, 3, 1)},
			{CaseSeq: 3, CaseName: "finds a product", Browser: "chromium", History: history("", 0, 0, 0)},
			{CaseSeq: 4, CaseName: "sorts the list", Browser: "chromium", History: history("passed", 7, 0, 2)},
			{CaseSeq: 5, CaseName: "applies a coupon", Browser: "firefox", History: history("failed", 10, 1, 0)},
			{CaseSeq: 5, CaseName: "applies a coupon", Browser: "webkit", PassedIn: []string{"chromium"}, History: history("passed", 10, 0, 0)},
		}, "", "main")
	want := "**Qualflare: 6 of 48 tests failed, 1 new** · [Open launch #88](" + link + ")\n" +
		"\n| Failed test | Failed in | Passed in | On `main` |\n|---|---|---|---|\n" +
		"| `applies a coupon` | `firefox`, `webkit` | – | `firefox` also fails, `webkit` **passed: new** |\n" +
		"| `finds a product` | `chromium` | – | no result yet |\n" +
		"| `pays by card` | `chromium` | – | failed 3 of the last 10 |\n" +
		"| `sorts the list` | `chromium` | – | flaky in 2 of the last 7 |\n" +
		"| `remembers the user` | `webkit` | – | also fails |\n" +
		"\n42 passed\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarkdown_ComparedWithoutBrowsers(t *testing.T) {
	got := Markdown(Launch{Seq: 1, TotalCount: 1, FailedCount: 1},
		[]Failure{{CaseName: "pays", History: history("passed", 1, 0, 0)}}, "", "a|b")
	if want := "| Failed test | On `a│b` |\n|---|---|\n| `pays` | **passed: new** |\n"; !strings.Contains(got, want) {
		t.Errorf("lacks %q:\n%s", want, got)
	}
}

func TestMarkdown_NewInTheHeadline(t *testing.T) {
	isNew, fails := history("passed", 5, 0, 0), history("failed", 5, 5, 0)
	unstable, unknown := history("passed", 5, 1, 0), history("", 0, 0, 0)
	for name, tc := range map[string]struct {
		failing   int64
		histories []*History
		want      string
	}{
		"all new":                       {2, []*History{isNew, isNew}, "2 of 9 tests failed, 2 new**"},
		"all known":                     {2, []*History{fails, fails}, "2 of 9 tests failed, none new**"},
		"an unknown one may be new":     {2, []*History{fails, unknown}, "2 of 9 tests failed**"},
		"an unstable one may be new":    {2, []*History{fails, unstable}, "2 of 9 tests failed**"},
		"not every failure was read":    {3, []*History{isNew, fails}, "3 of 9 tests failed**"},
		"the branch has no results":     {2, []*History{unknown, unknown}, "2 of 9 tests failed**"},
		"the server doesn't compare":    {2, []*History{nil, nil}, "2 of 9 tests failed**"},
		"only one test has been judged": {2, []*History{nil, fails}, "2 of 9 tests failed**"},
	} {
		t.Run(name, func(t *testing.T) {
			failures := make([]Failure, 0, len(tc.histories))
			for i, h := range tc.histories {
				failures = append(failures, Failure{CaseSeq: int64(i), CaseName: "t", History: h})
			}
			got := Markdown(Launch{Seq: 1, TotalCount: 9, FailedCount: tc.failing}, failures, "", "main")
			if !strings.Contains(got, tc.want) {
				t.Errorf("lacks %q:\n%s", tc.want, got)
			}
			if compares := strings.Contains(got, "On `main`"); compares != (strings.HasPrefix(name, "the ") == false) {
				t.Errorf("branch column = %v:\n%s", compares, got)
			}
		})
	}
}

// A new failure far down the list must not fall behind the ten rows of the table.
func TestMarkdown_NewFailuresComeFirst(t *testing.T) {
	failures := make([]Failure, 0, 30)
	for i := range 30 {
		h := history("failed", 3, 3, 0)
		if i == 29 {
			h = history("passed", 3, 0, 0)
		}
		failures = append(failures, Failure{CaseSeq: int64(i), CaseName: fmt.Sprintf("test %d", i), History: h})
	}
	got := Markdown(Launch{Seq: 1, TotalCount: 30, FailedCount: 30}, failures, "", "main")
	if !strings.Contains(got, "|---|---|\n| `test 29` | **passed: new** |\n| `test 0` |") {
		t.Errorf("the new failure isn't first:\n%s", got)
	}
}
