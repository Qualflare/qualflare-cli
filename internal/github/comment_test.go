package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const secret = "ghs_not_a_real_token"

// fakeGitHub keeps the comments of pull request 12 of acme/shop.
type fakeGitHub struct {
	comments []comment
	status   int // answers every request with it when set
	writes   []string
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+secret {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var in struct{ Body string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	const base = "/repos/acme/shop/issues/"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == base+"12/comments":
		page := 0
		_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
		start := min((page-1)*perPage, len(f.comments))
		_ = json.NewEncoder(w).Encode(f.comments[start:min(start+perPage, len(f.comments))])
	case r.Method == http.MethodPost && r.URL.Path == base+"12/comments":
		c := comment{ID: int64(len(f.comments) + 1), Body: in.Body}
		c.User.Type = "Bot"
		f.comments = append(f.comments, c)
		f.writes = append(f.writes, "create")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	case r.Method == http.MethodPatch:
		var id int64
		_, _ = fmt.Sscanf(r.URL.Path, base+"comments/%d", &id)
		f.comments[id-1].Body = in.Body
		f.writes = append(f.writes, fmt.Sprintf("update %d", id))
		_, _ = w.Write([]byte(`{}`))
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

const pullRequestEvent = `{"pull_request":{"number":12,"head":{"sha":"headsha"}}}`

func jobFor(t *testing.T, f *fakeGitHub, runNumber, attempt string, extra map[string]string) Job {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	env := map[string]string{
		"GITHUB_API_URL": srv.URL, "GITHUB_TOKEN": secret, "GITHUB_REPOSITORY": "acme/shop", "GITHUB_SHA": "mergesha",
		"GITHUB_WORKFLOW": "CI", "GITHUB_JOB": "e2e", "GITHUB_RUN_NUMBER": runNumber, "GITHUB_RUN_ATTEMPT": attempt, "GITHUB_EVENT_PATH": "event.json",
	}
	for k, v := range extra {
		env[k] = v
	}
	j, err := JobFromEnv(func(k string) string { return env[k] }, func(string) ([]byte, error) { return []byte(pullRequestEvent), nil })
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func upsert(t *testing.T, j Job, body string, names ...string) Result {
	t.Helper()
	got, err := j.Upsert(context.Background(), body, names...)
	if err != nil {
		t.Fatalf("Upsert(%q) = %v", body, err)
	}
	return got
}

func TestUpsert_OneCommentThatIsUpdated(t *testing.T) {
	f := &fakeGitHub{}
	if got := upsert(t, jobFor(t, f, "7", "1", nil), "first"); got != Created {
		t.Fatalf("first run: %v, want Created", got)
	}
	if got := upsert(t, jobFor(t, f, "8", "1", nil), "second"); got != Updated {
		t.Fatalf("second run: %v, want Updated", got)
	}
	if got := upsert(t, jobFor(t, f, "8", "2", nil), "rerun"); got != Updated {
		t.Fatalf("a rerun: %v, want Updated", got)
	}
	// Run 7 was slow, or somebody started it again.
	if got := upsert(t, jobFor(t, f, "7", "3", nil), "old"); got != KeptNewer {
		t.Fatalf("an older run: %v, want KeptNewer", got)
	}
	if len(f.comments) != 1 || !strings.HasSuffix(f.comments[0].Body, "\nrerun") {
		t.Errorf("comments: %+v", f.comments)
	}
}

func TestUpsert_SeparateComments(t *testing.T) {
	f := &fakeGitHub{}
	upsert(t, jobFor(t, f, "7", "1", nil), "e2e")
	upsert(t, jobFor(t, f, "7", "1", map[string]string{"GITHUB_JOB": "unit"}), "unit")
	upsert(t, jobFor(t, f, "7", "1", nil), "matrix", "myapp", "ubuntu")
	upsert(t, jobFor(t, f, "7", "1", nil), "matrix", "myapp", "windows")
	if len(f.comments) != 4 {
		t.Errorf("%d comments, want 4", len(f.comments))
	}
}

// A comment somebody wrote stays, also when it copies our hidden line, and ours is found
// behind a full page of others.
func TestUpsert_LeavesOtherCommentsAlone(t *testing.T) {
	f := &fakeGitHub{}
	j := jobFor(t, f, "7", "1", nil)
	copied := comment{ID: 1, Body: fmt.Sprintf("<!-- qualflare key=%s run=1 attempt=1 -->\nmine", j.key(nil))}
	copied.User.Type = "User"
	f.comments = append(f.comments, copied)
	quoted := comment{ID: 2, Body: "> " + copied.Body}
	quoted.User.Type = "Bot"
	f.comments = append(f.comments, quoted)
	for len(f.comments) < perPage+5 {
		f.comments = append(f.comments, comment{ID: int64(len(f.comments) + 1), Body: "hello"})
	}
	upsert(t, j, "first")
	upsert(t, jobFor(t, f, "8", "1", nil), "second")
	want := fmt.Sprintf("create,update %d", perPage+6)
	if got := strings.Join(f.writes, ","); got != want {
		t.Errorf("writes %s, want %s", got, want)
	}
	if f.comments[0].Body != copied.Body || f.comments[1].Body != quoted.Body {
		t.Error("another comment was changed")
	}
}

func TestUpsert_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		env    map[string]string
		want   string
	}{
		"missing right": {403, nil, "pull-requests: write"},
		"not visible":   {404, nil, "pull-requests: write"},
		"bad token":     {401, nil, "refused the token"},
		"rate limit":    {429, nil, "rate limit"},
		"GitHub down":   {502, nil, "answered 502"},
		"redirect":      {301, nil, "answered 301"},
		"no token":      {0, map[string]string{"GITHUB_TOKEN": ""}, "GITHUB_TOKEN is not set"},
		"no repository": {0, map[string]string{"GITHUB_REPOSITORY": "../x"}, "GITHUB_REPOSITORY"},
		"plain http":    {0, map[string]string{"GITHUB_API_URL": "http://github.example.com"}, "https://"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := jobFor(t, &fakeGitHub{status: tc.status}, "7", "1", tc.env).Upsert(context.Background(), "x")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Error("the error holds the token")
			}
		})
	}
}

func TestRepoName(t *testing.T) {
	for name, want := range map[string]bool{
		"acme/shop": true, "acme/.github": true, "acme/a.b-c_d": true, "a_b/x": true,
		"": false, "acme": false, "../x": false, "acme/..": false, "acme/.": false, "acme/x/y": false, "acme/x?y": false,
	} {
		if got := repoName.MatchString(name); got != want {
			t.Errorf("repoName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestJobFromEnv(t *testing.T) {
	read := func(body string) func(string) ([]byte, error) {
		return func(string) ([]byte, error) { return []byte(body), nil }
	}
	env := func(k string) string { return map[string]string{"GITHUB_EVENT_PATH": "e", "GITHUB_SHA": "mergesha"}[k] }
	for name, body := range map[string]string{"a push": `{"ref":"refs/heads/main"}`, "not JSON": `<`, "no number": `{"pull_request":{}}`} {
		j, err := JobFromEnv(env, read(body))
		if !errors.Is(err, ErrNotPullRequest) {
			t.Errorf("%s: err = %v, want ErrNotPullRequest", name, err)
		}
		if _, err := j.Upsert(context.Background(), "x"); !errors.Is(err, ErrNotPullRequest) {
			t.Errorf("%s: Upsert err = %v", name, err)
		}
	}
	j, err := JobFromEnv(env, read(pullRequestEvent))
	if err != nil || j.PullRequest() != 12 {
		t.Fatalf("job %+v, err %v", j, err)
	}
	// Only the merge commit GitHub made is replaced by the commit people know.
	if j.HeadCommit("mergesha") != "headsha" || j.HeadCommit("another") != "" || j.HeadCommit("") != "" {
		t.Error("HeadCommit")
	}
}
