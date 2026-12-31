package config

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxCommitMessageBytes caps what the CLI uploads. The server keeps only the first
// line, so a pathological message must never count against the upload size limit.
const maxCommitMessageBytes = 4096

// machineMergeSubject matches the first line of a message no human wrote: the
// synthetic merge commit a CI checks out for a pull request ("Merge <sha> into
// <sha>", or "Merge commit '<sha>'" from older checkouts). Human merge subjects
// such as "Merge pull request #12 from ..." do not match, and still name the launch.
var machineMergeSubject = regexp.MustCompile(`^Merge (?:[0-9a-f]{40} into [0-9a-f]{40}|commit '[0-9a-f]{40}')`)

// detectCommitMessage works out the message of the commit being reported, so the
// launch can be named by its subject line. The rule:
//
//   - QF_NO_COMMIT_MESSAGE (true or 1) sends no message at all, even when
//     QF_COMMIT_MESSAGE is set.
//   - QF_COMMIT_MESSAGE otherwise always wins.
//   - A pull/merge-request build checks out a synthetic merge commit whose message
//     says nothing about the change, so there the CI message variables and git are
//     skipped. GitLab uses CI_MERGE_REQUEST_TITLE; GitHub pull_request(_target,
//     _review, _review_comment) events, a refs/pull/ GITHUB_REF and any event
//     payload that carries a pull_request object use the PR title and nothing
//     else; Jenkins uses CHANGE_TITLE when CHANGE_ID is set. Azure
//     (BUILD_REASON=PullRequest), Bitbucket (BITBUCKET_PR_ID), Travis
//     (TRAVIS_PULL_REQUEST other than "false") and Jenkins without a title send
//     nothing, as does a GitHub merge_group event.
//   - Otherwise, in order: CI_COMMIT_TITLE (GitLab), BUILD_SOURCEVERSIONMESSAGE
//     (Azure), BUILDKITE_MESSAGE, the GitHub event file's head_commit.message (only
//     when head_commit.id is the reported commit, if that is known), then
//     git log -1 <commit>. A git message whose first line is a machine-made merge
//     ("Merge <40-hex> into <40-hex>", "Merge commit '<40-hex>'") is dropped.
//
// The message is cut to 4096 bytes on a rune boundary; the server keeps the first
// line. It returns "" when nothing is found.
func detectCommitMessage(
	env func(string) string,
	readFile func(string) ([]byte, error),
	gitMessage func(sha string) string,
	commit string,
) string {
	if isTruthy(env("QF_NO_COMMIT_MESSAGE")) {
		return ""
	}
	return capMessage(selectCommitMessage(env, readFile, gitMessage, commit))
}

func selectCommitMessage(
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
	if env("CHANGE_ID") != "" {
		return nonBlank(env("CHANGE_TITLE"))
	}
	if env("BUILD_REASON") == "PullRequest" ||
		env("BITBUCKET_PR_ID") != "" ||
		isTravisPullRequest(env("TRAVIS_PULL_REQUEST")) {
		return ""
	}

	for _, key := range []string{"CI_COMMIT_TITLE", "BUILD_SOURCEVERSIONMESSAGE", "BUILDKITE_MESSAGE"} {
		if m := nonBlank(env(key)); m != "" {
			return m
		}
	}
	// The event's head commit is not the reported one when the commit was overridden.
	if commit == "" || event.HeadCommit.ID == commit {
		if m := nonBlank(event.HeadCommit.Message); m != "" {
			return m
		}
	}
	if commit == "" {
		return ""
	}
	m := nonBlank(gitMessage(commit))
	if machineMergeSubject.MatchString(firstLine(m)) {
		return ""
	}
	return m
}

// capMessage cuts m to maxCommitMessageBytes without splitting a character.
func capMessage(m string) string {
	if len(m) <= maxCommitMessageBytes {
		return m
	}
	cut := maxCommitMessageBytes
	for cut > 0 && !utf8.RuneStart(m[cut]) {
		cut--
	}
	return m[:cut]
}

// firstLine returns the first non-blank line of m, trimmed.
func firstLine(m string) string {
	for _, line := range strings.Split(m, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// isTruthy parses a switch the way envBool does.
func isTruthy(v string) bool {
	return v == "true" || v == "1"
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
		Number int32  `json:"number"`
		Title  string `json:"title"`
	} `json:"pull_request"`
	HeadCommit struct {
		ID      string `json:"id"`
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
