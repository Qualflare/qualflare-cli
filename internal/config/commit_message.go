package config

import (
	"encoding/json"
	"strings"
)

// detectCommitMessage works out the message of the commit being reported, so the
// launch can be named by its subject line. The sources, in order:
//
//	QF_COMMIT_MESSAGE
//	CI_MERGE_REQUEST_TITLE (GitLab, merge-request pipelines only)
//	CI_COMMIT_TITLE (GitLab)
//	BUILD_SOURCEVERSIONMESSAGE (Azure Pipelines)
//	BUILDKITE_MESSAGE
//	the GitHub event file (push head commit)
//	git log -1 <commit>
//
// A pull/merge-request build checks out a synthetic merge commit whose message
// says nothing about the change, so there the CI message variables and git are
// skipped: GitHub pull_request(_target) events use the PR title and nothing
// else, and builds with no title source send no message at all.
// QF_COMMIT_MESSAGE always wins. It returns "" when nothing is found; the
// server keeps only the first line, so the full message is returned.
func detectCommitMessage(
	env func(string) string,
	readFile func(string) ([]byte, error),
	gitMessage func(sha string) string,
	commit string,
) string {
	if m := nonBlank(env("QF_COMMIT_MESSAGE")); m != "" {
		return m
	}
	if m := nonBlank(env("CI_MERGE_REQUEST_TITLE")); m != "" {
		return m
	}

	event := readGitHubEvent(env, readFile)
	eventName := env("GITHUB_EVENT_NAME")
	if eventName == "merge_group" {
		return ""
	}
	if isGitHubPullRequest(eventName, env("GITHUB_REF"), event) {
		if event.PullRequest == nil {
			return ""
		}
		return nonBlank(event.PullRequest.Title)
	}
	if env("BUILD_REASON") == "PullRequest" ||
		env("BITBUCKET_PR_ID") != "" ||
		env("CHANGE_ID") != "" ||
		isTravisPullRequest(env("TRAVIS_PULL_REQUEST")) {
		return ""
	}

	for _, key := range []string{"CI_COMMIT_TITLE", "BUILD_SOURCEVERSIONMESSAGE", "BUILDKITE_MESSAGE"} {
		if m := nonBlank(env(key)); m != "" {
			return m
		}
	}
	if m := nonBlank(event.HeadCommit.Message); m != "" {
		return m
	}
	if commit == "" {
		return ""
	}
	return nonBlank(gitMessage(commit))
}

// isGitHubPullRequest reports a GitHub run on a pull request, whose checked-out
// commit is a synthetic merge commit: by event name, by a refs/pull/ ref, or by an
// event payload that carries a pull_request object.
func isGitHubPullRequest(eventName, ref string, event githubEvent) bool {
	switch eventName {
	case "pull_request", "pull_request_target", "pull_request_review", "pull_request_review_comment":
		return true
	}
	return strings.HasPrefix(ref, "refs/pull/") || event.PullRequest != nil
}

// isTravisPullRequest: Travis sets TRAVIS_PULL_REQUEST to "false" on non-PR builds.
func isTravisPullRequest(v string) bool {
	return v != "" && v != "false"
}

// githubEvent is the part of the GitHub event payload the CLI reads.
type githubEvent struct {
	PullRequest *struct {
		Title string `json:"title"`
	} `json:"pull_request"`
	HeadCommit struct {
		Message string `json:"message"`
	} `json:"head_commit"`
}

// readGitHubEvent returns the event payload, or the zero value when the file is
// not set, unreadable or not valid JSON, so the caller falls through to the next
// source.
func readGitHubEvent(env func(string) string, readFile func(string) ([]byte, error)) githubEvent {
	var event githubEvent
	path := env("GITHUB_EVENT_PATH")
	if path == "" {
		return event
	}
	data, err := readFile(path)
	if err != nil {
		return githubEvent{}
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return githubEvent{}
	}
	return event
}

// nonBlank returns s, or "" when it holds only whitespace.
func nonBlank(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return s
}
