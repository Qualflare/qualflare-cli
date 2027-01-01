package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// launchAPI answers with one launch, #88, and its failed tests, 20 per page.
func launchAPI(browser string, failing int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/launch/88":
			_, _ = fmt.Fprintf(w, `{"seq":88,"url":"https://app.example.com/l/88","commit":"mergesha99","totalCount":50,"passedCount":%d,"failedCount":%d}`, 50-failing, failing)
		case "/api/v1/launch/88/failures":
			page := 1
			_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
			var items []string
			for i := (page - 1) * 20; i < min(page*20, failing); i++ {
				items = append(items, fmt.Sprintf(`{"caseSeq":1,"caseName":"checkout","browser":"%s","error":"the password is hunter2"}`, strings.ReplaceAll(browser, "N", strconv.Itoa(i))))
			}
			_, _ = fmt.Fprintf(w, `{"items":[%s],"paging":{"pages":%d}}`, strings.Join(items, ","), (failing+19)/20)
		default:
			http.NotFound(w, r)
		}
	}
}

// actionsJob is the environment of a job on pull request 12, whose GitHub is handler.
func actionsJob(t *testing.T, handler http.HandlerFunc) map[string]string {
	t.Helper()
	gh := httptest.NewServer(handler)
	t.Cleanup(gh.Close)
	event := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(event, []byte(`{"pull_request":{"number":12,"head":{"sha":"headsha123"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"GITHUB_ACTIONS": "true", "GITHUB_API_URL": gh.URL, "GITHUB_TOKEN": "ghs_x", "GITHUB_REPOSITORY": "acme/shop", "GITHUB_SHA": "mergesha99",
		"GITHUB_WORKFLOW": "CI", "GITHUB_JOB": "e2e", "GITHUB_RUN_NUMBER": "7", "GITHUB_RUN_ATTEMPT": "1", "GITHUB_EVENT_PATH": event,
	}
}

func noGitHub() map[string]string {
	return map[string]string{"GITHUB_ACTIONS": "", "GITHUB_EVENT_PATH": "", "GITHUB_SHA": "", "GITHUB_TOKEN": ""}
}

func TestLaunchSummary_PrintsMarkdown(t *testing.T) {
	res := runQF(t, launchAPI("webkit", 1), noGitHub(), "launch", "summary", "88")
	const want = "❌ **Qualflare: 1 of 50 tests failed** · 49 passed · commit `mergesh` · [Open launch #88](https://app.example.com/l/88)\n\n" +
		"| Failed test | Failed in | Passed in |\n|---|---|---|\n| `checkout` | `webkit` | – |\n"
	if res.exit != exitOK || res.stdout != want {
		t.Fatalf("exit %d, stdout:\n%s\nwant:\n%s\nstderr: %s", res.exit, res.stdout, want, res.stderr)
	}
}

// Every page is read when browsers are named: a test's other browsers can be on a later one.
func TestLaunchSummary_ReadsEveryPageForBrowsers(t *testing.T) {
	res := runQF(t, launchAPI("browser N.", 25), noGitHub(), "launch", "summary", "88")
	if res.exit != exitOK || !strings.Contains(res.stdout, "`browser 9.`, 15 more |") || strings.Contains(res.stdout, "more failure") {
		t.Errorf("exit %d, stdout:\n%s", res.exit, res.stdout)
	}
}

func TestLaunchSummary_CommentsOnThePullRequest(t *testing.T) {
	var posted string
	env := actionsJob(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			var in struct{ Body string }
			_ = json.Unmarshal(b, &in)
			posted = in.Body
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(`[]`))
	})
	env["GITHUB_SERVER_URL"], env["GITHUB_RUN_ID"], env["GITHUB_RUN_ATTEMPT"] = "https://github.com", "123", "2"
	res := runQF(t, launchAPI("", 1), env, "launch", "summary", "88", "--github-comment", "--comment-name", "ubuntu")
	if res.exit != exitOK || !strings.Contains(res.stderr, "Commented on pull request #12.") {
		t.Fatalf("exit %d, stderr: %s", res.exit, res.stderr)
	}
	for _, want := range []string{"1 of 50 tests failed", "`checkout`", "commit `headsha`", "[`CI / e2e / ubuntu`](https://github.com/acme/shop/actions/runs/123/attempts/2)"} {
		if !strings.Contains(posted, want) {
			t.Errorf("the comment lacks %q:\n%s", want, posted)
		}
	}
	if strings.Contains(posted+res.stdout, "hunter2") {
		t.Error("the report holds an error text")
	}
}

// The tests ran and the results are uploaded: a missing right must not fail the job.
func TestLaunchSummary_CommentProblemIsAWarning(t *testing.T) {
	env := actionsJob(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	res := runQF(t, launchAPI("", 1), env, "launch", "summary", "88", "--github-comment")
	if res.exit != exitOK || !strings.HasPrefix(res.stdout, "❌ **Qualflare:") {
		t.Fatalf("exit %d, stdout: %s", res.exit, res.stdout)
	}
	if !strings.Contains(res.stderr, "::warning title=Qualflare::") || !strings.Contains(res.stderr, "pull-requests: write") {
		t.Errorf("stderr: %s", res.stderr)
	}
}

// One job can upload to two projects; each keeps its own comment.
func TestLaunchSummary_OneCommentPerProject(t *testing.T) {
	var firstLines []string
	env := actionsJob(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var in struct{ Body string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			line, _, _ := strings.Cut(in.Body, "\n")
			firstLines = append(firstLines, line)
		}
		_, _ = w.Write([]byte(`[]`))
	})
	env["QF_TOKEN"] = "qf_test_token"
	for _, project := range []string{"web", "mobile", "web"} {
		res := runQFWith(t, runOpts{handler: launchAPI("", 1), env: env, args: []string{project, "launch", "summary", "88", "--github-comment"}})
		if res.exit != exitOK {
			t.Fatalf("exit %d, stderr: %s", res.exit, res.stderr)
		}
	}
	if len(firstLines) != 3 || firstLines[0] == firstLines[1] || firstLines[0] != firstLines[2] {
		t.Errorf("hidden lines: %q", firstLines)
	}
}

func TestLaunchSummary_NoPullRequestNoComment(t *testing.T) {
	res := runQF(t, launchAPI("", 0), noGitHub(), "launch", "summary", "88", "--github-comment")
	if res.exit != exitOK || !strings.Contains(res.stderr, "not for a pull request") || strings.Contains(res.stderr, "warning") {
		t.Errorf("exit %d, stderr: %s", res.exit, res.stderr)
	}
}

func TestLaunchSummary_Refusals(t *testing.T) {
	if res := runQF(t, launchAPI("", 0), noGitHub(), "launch", "summary", "99"); res.exit != 5 || res.stdout != "" {
		t.Errorf("a missing launch: exit %d, stdout %q", res.exit, res.stdout)
	}
	if res := runQF(t, launchAPI("", 0), noGitHub(), "launch", "summary", "88", "--comment-name", "x"); res.exit == exitOK {
		t.Error("--comment-name without --github-comment was accepted")
	}
}

func TestCollect_PrintsTheLaunchLink(t *testing.T) {
	const link = "https://app.example.com/project/acme/launches?p=launch&p.seq=7"
	res := runQF(t, created(`{"seq":7,"url":"`+link+`"}`), nil, mixedCollectArgs(t, "--output", "json")...)
	if res.exit != exitOK || !strings.Contains(res.stderr, "View it in Qualflare: "+link+"\n") {
		t.Errorf("exit %d, stderr: %s", res.exit, res.stderr)
	}
	if want := `{"launch":7,"url":"https://app.example.com/project/acme/launches?p=launch&p.seq=7","total":3,`; !strings.HasPrefix(res.stdout, want) {
		t.Errorf("stdout = %q, want it to start with %q", res.stdout, want)
	}
}
