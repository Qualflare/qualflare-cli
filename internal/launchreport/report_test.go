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
		}, "")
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
			if got := Markdown(tc.launch, nil, ""); got != tc.want {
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
	got := Markdown(Launch{Seq: 1, TotalCount: 30, FailedCount: 24, PassedCount: 6}, failures, "abcdef0123")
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
