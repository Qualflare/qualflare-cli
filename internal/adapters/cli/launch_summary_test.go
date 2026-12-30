package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qualflare-cli/internal/config"
)

// launchClient answers each request with the body under "<path>" or "<path>?page=<n>".
type launchClient struct {
	stubAPIClient
	bodies map[string]string
	asked  []string
}

func (l *launchClient) Get(_ context.Context, path string, params url.Values) (json.RawMessage, error) {
	key := strings.TrimPrefix(path, apiV1)
	if page := params.Get("page"); page != "" {
		key += "?page=" + page
	}
	if branch := params.Get("compareWith"); branch != "" {
		key += "&compareWith=" + branch
	}
	l.asked = append(l.asked, key)
	body, ok := l.bodies[key]
	if !ok {
		return nil, errors.New("no answer for " + key)
	}
	return json.RawMessage(body), nil
}

const (
	failedLaunch = `{"seq":7,"totalCount":3,"passedCount":1,"failedCount":2}`
	pageOne      = `{"items":[{"caseSeq":1,"caseName":"pays","browser":"firefox"}],"paging":{"pages":2}}`
	pageTwo      = `{"items":[{"caseSeq":1,"caseName":"pays","browser":"webkit"}],"paging":{"pages":2}}`
)

// summaryOf runs `launch summary <args>` against bodies and returns stdout, the warnings and
// the requests.
func summaryOf(t *testing.T, bodies map[string]string, args ...string) (stdout, warnings string, asked []string, err error) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.APIKey, cfg.Quiet = "qf_token", true
	client := &launchClient{bodies: bodies}
	c := NewCLI(nil, cfg, nil, client, nil)
	var errOut strings.Builder
	c.errOut = &errOut
	stdout = captureStdout(t, func() { err = run(t, c.createLaunchCommand(), append([]string{"summary"}, args...)...) })
	return stdout, errOut.String(), client.asked, err
}

// outsideActions clears what a CI job running these tests has set.
func outsideActions(t *testing.T) {
	t.Helper()
	for _, k := range []string{"GITHUB_ACTIONS", "GITHUB_EVENT_PATH", "GITHUB_TOKEN", "GITHUB_SHA", "GITHUB_BASE_REF"} {
		t.Setenv(k, "")
	}
}

func TestLaunchSummary_JoinsTheBrowsersOfEveryPage(t *testing.T) {
	outsideActions(t)
	out, _, asked, err := summaryOf(t, map[string]string{"/launch/7": failedLaunch, "/launch/7/failures?page=1": pageOne, "/launch/7/failures?page=2": pageTwo}, "7")
	if err != nil || !strings.Contains(out, "| `pays` | `firefox`, `webkit` | – |") || len(asked) != 3 {
		t.Errorf("err %v, asked %q, stdout:\n%s", err, asked, out)
	}
}

// Requests that can't change the report are not made.
func TestLaunchSummary_AsksOnlyForWhatItNeeds(t *testing.T) {
	outsideActions(t)
	for name, tc := range map[string]struct {
		bodies map[string]string
		want   int
	}{
		"nothing failed": {map[string]string{"/launch/7": `{"seq":7,"totalCount":1,"passedCount":1}`}, 1},
		"no browsers":    {map[string]string{"/launch/7": failedLaunch, "/launch/7/failures?page=1": `{"items":[{"caseName":"pays"}],"paging":{"pages":9}}`}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, asked, err := summaryOf(t, tc.bodies, "7"); err != nil || len(asked) != tc.want {
				t.Errorf("err %v, asked %q, want %d requests", err, asked, tc.want)
			}
		})
	}
}

// Half a report would look like a complete one, so any failed read prints nothing.
func TestLaunchSummary_FailedReadPrintsNothing(t *testing.T) {
	outsideActions(t)
	for name, bodies := range map[string]map[string]string{
		"no launch":              {},
		"unreadable launch":      {"/launch/7": `[]`},
		"no failures":            {"/launch/7": failedLaunch},
		"unreadable failures":    {"/launch/7": failedLaunch, "/launch/7/failures?page=1": `[]`},
		"the second page is out": {"/launch/7": failedLaunch, "/launch/7/failures?page=1": pageOne},
	} {
		t.Run(name, func(t *testing.T) {
			if out, _, _, err := summaryOf(t, bodies, "7"); err == nil || out != "" {
				t.Errorf("err %v, stdout %q", err, out)
			}
		})
	}
}

func TestLaunchSummary_NeedsAToken(t *testing.T) {
	c := NewCLI(nil, config.DefaultConfig(), nil, &launchClient{}, nil)
	if err := run(t, c.createLaunchCommand(), "summary", "7"); err == nil || err.Error() != config.NoTokenMessage {
		t.Errorf("err = %v", err)
	}
}

func TestLaunchSummary_Comment(t *testing.T) {
	bodies := map[string]string{"/launch/7": `{"seq":7,"totalCount":1,"passedCount":1}`}
	event := filepath.Join(t.TempDir(), "event.json")
	if err := os.WriteFile(event, []byte(`{"pull_request":{"number":12}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		event    string
		comments string // GitHub's list of comments; "" refuses every request
		wrote    string
		warns    bool
	}{
		"new":                {event, `[]`, http.MethodPost, false},
		"refused":            {event, "", "", true},
		"not a pull request": {"", `[]`, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			outsideActions(t)
			wrote := ""
			gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.comments == "" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if r.Method != http.MethodGet {
					wrote = r.Method
				}
				_, _ = w.Write([]byte(tc.comments))
			}))
			defer gh.Close()
			for k, v := range map[string]string{"GITHUB_EVENT_PATH": tc.event, "GITHUB_API_URL": gh.URL, "GITHUB_TOKEN": "ghs_x", "GITHUB_REPOSITORY": "acme/shop"} {
				t.Setenv(k, v)
			}
			out, warnings, _, err := summaryOf(t, bodies, "7", "--github-comment", "--comment-name", "ubuntu")
			if err != nil || !strings.Contains(out, "1 test passed") {
				t.Fatalf("err %v, stdout %q", err, out)
			}
			if wrote != tc.wrote || strings.Contains(warnings, "no new Qualflare comment") != tc.warns {
				t.Errorf("wrote %q, warnings %q", wrote, warnings)
			}
		})
	}
}

func TestLaunchSummary_ComparesWithABranch(t *testing.T) {
	const (
		launch = `{"seq":7,"branch":"feature","totalCount":3,"passedCount":1,"failedCount":2}`
		one    = `{"items":[{"caseSeq":1,"caseName":"pays","history":{"lastStatus":"failed","results":3,"failed":1,"flaky":0}}],"paging":{"pages":2}}`
		two    = `{"items":[{"caseSeq":2,"caseName":"sorts","history":{"lastStatus":"passed","results":3,"failed":0,"flaky":0}}],"paging":{"pages":2}}`
	)
	for name, tc := range map[string]struct {
		baseRef string
		args    []string
		want    string
	}{
		"the launch's own branch":   {"", nil, "feature"},
		"the pull request's target": {"develop", nil, "develop"},
		"the branch that was named": {"develop", []string{"--compare-with", "main"}, "main"},
	} {
		t.Run(name, func(t *testing.T) {
			outsideActions(t)
			t.Setenv("GITHUB_BASE_REF", tc.baseRef)
			out, warnings, _, err := summaryOf(t, map[string]string{
				"/launch/7": launch,
				"/launch/7/failures?page=1&compareWith=" + tc.want: one,
				"/launch/7/failures?page=2&compareWith=" + tc.want: two,
			}, append([]string{"7"}, tc.args...)...)
			if err != nil || warnings != "" {
				t.Fatalf("err %v, warnings %q", err, warnings)
			}
			if !strings.Contains(out, "2 of 3 tests failed, 1 new**") || !strings.Contains(out, "| Failed test | On `"+tc.want+"` |\n|---|---|\n| `sorts` |") {
				t.Errorf("stdout:\n%s", out)
			}
		})
	}
}

// The developer still gets the report when the comparison fails, on any page.
func TestLaunchSummary_WithoutTheComparison(t *testing.T) {
	outsideActions(t)
	out, warnings, _, err := summaryOf(t, map[string]string{
		"/launch/7": failedLaunch,
		"/launch/7/failures?page=1&compareWith=main": pageOne,
		"/launch/7/failures?page=1":                  pageOne,
		"/launch/7/failures?page=2":                  pageTwo,
	}, "7", "--compare-with", "main")
	if err != nil || !strings.Contains(out, "| `pays` | `firefox`, `webkit` | – |") || !strings.Contains(warnings, "which failures are new") {
		t.Errorf("err %v, warnings %q, stdout:\n%s", err, warnings, out)
	}
}
