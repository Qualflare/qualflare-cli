// Package github keeps one comment on a pull request up to date from a GitHub Actions job.
package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"qualflare-cli/internal/version"
)

const (
	requestTimeout = 15 * time.Second
	maxBody        = 8 << 20
	perPage        = 100
	maxPages       = 30
)

// ErrNotPullRequest means the job does not run for a pull request, so there is nothing to
// comment on.
var ErrNotPullRequest = errors.New("this run is not for a pull request")

// Job is what a GitHub Actions job knows about itself.
type Job struct {
	apiURL  string
	token   string
	repo    string // owner/name
	pr      int64
	sha     string // the commit GitHub checked out: for a pull request, a merge commit
	headSHA string // the pull request's own newest commit
	name    string // "<workflow> / <job>", for people
	keyName string // the workflow's file and the job: two workflows can have the same name
	run     run
}

// run orders the runs of one workflow: its number, then the attempt.
type run struct{ number, attempt int64 }

func (r run) before(o run) bool {
	return r.number < o.number || (r.number == o.number && r.attempt < o.attempt)
}

// repoName is owner/name. No part may be "." or "..", which would change the request's path.
var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*/(?:[A-Za-z0-9_-]|\.+[A-Za-z0-9_-])[A-Za-z0-9._-]*$`)

// JobFromEnv reads the job from GitHub's environment. ErrNotPullRequest comes back with a
// Job that can't comment.
func JobFromEnv(env func(string) string, readFile func(string) ([]byte, error)) (Job, error) {
	j := Job{
		apiURL: strings.TrimRight(env("GITHUB_API_URL"), "/"),
		token:  strings.TrimSpace(env("GITHUB_TOKEN")),
		repo:   env("GITHUB_REPOSITORY"),
		sha:    env("GITHUB_SHA"),
		name:   strings.Trim(env("GITHUB_WORKFLOW")+" / "+env("GITHUB_JOB"), " /"),
	}
	// owner/repo/.github/workflows/ci.yml@refs/pull/12/merge. Run numbers count per file, so
	// comparing them is right only between runs of one file.
	workflow, _, _ := strings.Cut(env("GITHUB_WORKFLOW_REF"), "@")
	if workflow == "" {
		workflow = env("GITHUB_WORKFLOW")
	}
	j.keyName = workflow + "\x00" + env("GITHUB_JOB")
	if j.apiURL == "" {
		j.apiURL = "https://api.github.com"
	}
	j.run.number, _ = strconv.ParseInt(env("GITHUB_RUN_NUMBER"), 10, 64)
	j.run.attempt, _ = strconv.ParseInt(env("GITHUB_RUN_ATTEMPT"), 10, 64)

	var event struct {
		PullRequest *struct {
			Number int64 `json:"number"`
			Head   struct {
				SHA string `json:"sha"`
			} `json:"head"`
		} `json:"pull_request"`
	}
	if path := env("GITHUB_EVENT_PATH"); path != "" {
		if data, err := readFile(path); err == nil {
			_ = json.Unmarshal(data, &event)
		}
	}
	if event.PullRequest == nil || event.PullRequest.Number <= 0 {
		return j, ErrNotPullRequest
	}
	j.pr, j.headSHA = event.PullRequest.Number, event.PullRequest.Head.SHA
	return j, nil
}

// Name is "<workflow> / <job>".
func (j Job) Name() string { return j.name }

// PullRequest is the pull request's number.
func (j Job) PullRequest() int64 { return j.pr }

// HeadCommit is the pull request's newest commit when launchCommit is the merge commit GitHub
// made for this run, and "" otherwise. Nobody finds the merge commit in the pull request.
func (j Job) HeadCommit(launchCommit string) string {
	if launchCommit != "" && launchCommit == j.sha {
		return j.headSHA
	}
	return ""
}

// Result says what Upsert did.
type Result int

// The outcomes of Upsert.
const (
	Created Result = iota
	Updated
	KeptNewer // a newer run has already written the comment
)

// marker is the hidden first line that finds our comment again and says which run wrote it.
var marker = regexp.MustCompile(`^<!-- qualflare key=([0-9a-f]{16}) run=(\d+) attempt=(\d+) -->`)

// key tells the comments of one pull request apart: by workflow, job, and whatever else the
// caller names.
func (j Job) key(names []string) string {
	sum := sha256.Sum256([]byte(strings.Join(append([]string{j.keyName}, names...), "\x00")))
	return hex.EncodeToString(sum[:8])
}

type comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User struct {
		Type string `json:"type"`
	} `json:"user"`
}

// Upsert writes body as a comment on the pull request, or replaces the one an earlier run of
// this job wrote. names separates several comments of one job.
func (j Job) Upsert(ctx context.Context, body string, names ...string) (Result, error) {
	if j.pr <= 0 {
		return 0, ErrNotPullRequest
	}
	if j.token == "" {
		return 0, errors.New("GITHUB_TOKEN is not set")
	}
	if !repoName.MatchString(j.repo) {
		return 0, errors.New("GITHUB_REPOSITORY is not set to an owner/name")
	}
	if err := checkAPIURL(j.apiURL); err != nil {
		return 0, err
	}
	key := j.key(names)
	body = fmt.Sprintf("<!-- qualflare key=%s run=%d attempt=%d -->\n%s", key, j.run.number, j.run.attempt, body)

	id, by, err := j.find(ctx, key)
	if err != nil {
		return 0, err
	}
	switch {
	case id == 0:
		return Created, j.do(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/comments", j.pr), map[string]string{"body": body}, nil)
	case j.run.before(by):
		return KeptNewer, nil
	default:
		return Updated, j.do(ctx, http.MethodPatch, fmt.Sprintf("/issues/comments/%d", id), map[string]string{"body": body}, nil)
	}
}

// find returns the comment with our key and the run that wrote it, or 0. Only a bot's comment
// counts: a person who copies the hidden line keeps their comment.
func (j Job) find(ctx context.Context, key string) (int64, run, error) {
	for page := 1; page <= maxPages; page++ {
		var comments []comment
		if err := j.do(ctx, http.MethodGet, fmt.Sprintf("/issues/%d/comments?per_page=%d&page=%d", j.pr, perPage, page), nil, &comments); err != nil {
			return 0, run{}, err
		}
		for _, c := range comments {
			m := marker.FindStringSubmatch(c.Body)
			if m == nil || m[1] != key || c.User.Type != "Bot" {
				continue
			}
			var by run
			by.number, _ = strconv.ParseInt(m[2], 10, 64)
			by.attempt, _ = strconv.ParseInt(m[3], 10, 64)
			return c.ID, by, nil
		}
		if len(comments) < perPage {
			break
		}
	}
	return 0, run{}, nil
}

// checkAPIURL keeps the token off an unencrypted connection, except to this machine.
func checkAPIURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("GITHUB_API_URL is not an address")
	}
	if u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")) {
		return nil
	}
	return errors.New("GITHUB_API_URL must start with https://")
}

// client follows no redirect: the token goes to GitHub's API only.
var client = &http.Client{
	Timeout:       requestTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (j Job) do(ctx context.Context, method, path string, in, out any) error {
	var payload io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, j.apiURL+"/repos/"+j.repo+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+j.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", version.UserAgent())
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach GitHub: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("could not read GitHub's answer: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""),
		resp.StatusCode == http.StatusTooManyRequests:
		return errors.New("GitHub's rate limit is reached")
	case resp.StatusCode == http.StatusUnauthorized:
		return errors.New("GitHub refused the token (401)")
	case resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("GitHub refused it (%s). If the job has no \"pull-requests: write\" permission, add it. "+
			"A pull request from a fork never gets this right", reason(resp.StatusCode, data))
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return fmt.Errorf("GitHub answered %s", reason(resp.StatusCode, data))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("GitHub's answer could not be read")
	}
	return nil
}

// reason is the status with GitHub's own message on one line, for example
// "403 Resource not accessible by integration".
func reason(status int, body []byte) string {
	var answer struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &answer)
	message := strings.Join(strings.FieldsFunc(answer.Message, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if runes := []rune(message); len(runes) > 200 {
		message = string(runes[:200]) + "…"
	}
	return strings.TrimSpace(strconv.Itoa(status) + " " + message)
}
