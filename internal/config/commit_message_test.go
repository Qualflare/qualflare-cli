package config

import (
	"errors"
	"strings"
	"testing"
)

func TestDetectCommitMessage(t *testing.T) {
	const eventPath = "/event.json"
	tests := []struct {
		name    string
		env     map[string]string
		event   string // contents of eventPath; "" means unreadable
		git     string
		want    string
		wantGit bool
	}{
		{name: "QF_COMMIT_MESSAGE alone", env: map[string]string{"QF_COMMIT_MESSAGE": "feat: a"}, want: "feat: a"},
		{name: "GitLab commit title", env: map[string]string{"CI_COMMIT_TITLE": "fix: b"}, want: "fix: b"},
		{name: "Azure source version message", env: map[string]string{"BUILD_SOURCEVERSIONMESSAGE": "fix: c"}, want: "fix: c"},
		{name: "Buildkite message", env: map[string]string{"BUILDKITE_MESSAGE": "fix: d"}, want: "fix: d"},
		{name: "git only", git: "fix: e\n\nbody", want: "fix: e\n\nbody", wantGit: true},
		{
			name: "QF_COMMIT_MESSAGE beats every other source",
			env: map[string]string{
				"QF_COMMIT_MESSAGE": "mine", "CI_MERGE_REQUEST_TITLE": "mr", "CI_COMMIT_TITLE": "ct",
				"BUILD_SOURCEVERSIONMESSAGE": "az", "BUILDKITE_MESSAGE": "bk",
				"GITHUB_EVENT_NAME": "pull_request", "GITHUB_EVENT_PATH": eventPath, "BUILD_REASON": "PullRequest",
			},
			event: `{"pull_request":{"title":"pr"},"head_commit":{"message":"hc"}}`,
			git:   "git",
			want:  "mine",
		},
		{
			name: "GitLab MR title beats commit title",
			env:  map[string]string{"CI_MERGE_REQUEST_TITLE": "mr title", "CI_COMMIT_TITLE": "commit title"},
			want: "mr title",
		},
		{
			name:  "GitHub pull_request uses the PR title, not git",
			env:   map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_EVENT_PATH": eventPath},
			event: `{"pull_request":{"title":"Add X"}}`,
			git:   "Merge abc into def",
			want:  "Add X",
		},
		{
			name:  "GitHub pull_request_target uses the PR title, not git",
			env:   map[string]string{"GITHUB_EVENT_NAME": "pull_request_target", "GITHUB_EVENT_PATH": eventPath},
			event: `{"pull_request":{"title":"Add X"}}`,
			git:   "Merge abc into def",
			want:  "Add X",
		},
		{
			name:  "GitHub push uses the full head commit message",
			env:   map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": eventPath},
			event: `{"head_commit":{"id":"abc123","message":"fix: y\n\nbody"}}`,
			git:   "git",
			want:  "fix: y\n\nbody",
		},
		{
			name:    "GitHub push without head_commit falls back to git",
			env:     map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": eventPath},
			event:   `{}`,
			git:     "from git",
			want:    "from git",
			wantGit: true,
		},
		{
			name:    "unreadable event file falls back to git",
			env:     map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": eventPath},
			git:     "from git",
			want:    "from git",
			wantGit: true,
		},
		{
			name:    "invalid event JSON falls back to git",
			env:     map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": eventPath},
			event:   `{not json`,
			git:     "from git",
			want:    "from git",
			wantGit: true,
		},
		{
			name:  "pull_request with an empty title sends nothing and skips git",
			env:   map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_EVENT_PATH": eventPath},
			event: `{"pull_request":{"title":""}}`,
			git:   "Merge abc into def",
			want:  "",
		},
		{
			name: "pull_request with an unreadable event file sends nothing and skips git",
			env:  map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_EVENT_PATH": eventPath},
			git:  "Merge abc into def",
			want: "",
		},
		{
			name:  "merge_group sends nothing and skips git",
			env:   map[string]string{"GITHUB_EVENT_NAME": "merge_group", "GITHUB_EVENT_PATH": eventPath},
			event: `{"head_commit":{"message":"hc"}}`,
			git:   "git",
			want:  "",
		},
		{
			name: "Azure pull request skips the CI variable and git",
			env:  map[string]string{"BUILD_REASON": "PullRequest", "BUILD_SOURCEVERSIONMESSAGE": "Merged PR 7"},
			git:  "git",
			want: "",
		},
		{name: "Bitbucket pull request", env: map[string]string{"BITBUCKET_PR_ID": "12"}, git: "git", want: ""},
		{name: "Jenkins change", env: map[string]string{"CHANGE_ID": "12"}, git: "git", want: ""},
		{name: "CircleCI builds the branch head, so git is used", env: map[string]string{"CIRCLE_PULL_REQUEST": "https://github.com/o/r/pull/1"}, git: "real subject", want: "real subject", wantGit: true},
		{name: "Travis pull request", env: map[string]string{"TRAVIS_PULL_REQUEST": "12"}, git: "git", want: ""},
		{name: "Travis push build falls through to git", env: map[string]string{"TRAVIS_PULL_REQUEST": "false"}, git: "from git", want: "from git", wantGit: true},
		{
			name:  "pull_request_review uses the PR title, not git",
			env:   map[string]string{"GITHUB_EVENT_NAME": "pull_request_review", "GITHUB_EVENT_PATH": eventPath},
			event: `{"pull_request":{"title":"Add X"}}`,
			git:   "Merge abc into def",
			want:  "Add X",
		},
		{
			name: "pull_request_review_comment with an unreadable event file sends nothing",
			env:  map[string]string{"GITHUB_EVENT_NAME": "pull_request_review_comment", "GITHUB_EVENT_PATH": eventPath},
			git:  "Merge abc into def",
			want: "",
		},
		{
			name: "refs/pull ref on another event sends nothing and skips git",
			env:  map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/pull/7/merge"},
			git:  "Merge abc into def",
			want: "",
		},
		{
			name:  "unknown event whose payload has a pull_request uses its title",
			env:   map[string]string{"GITHUB_EVENT_NAME": "issue_comment", "GITHUB_EVENT_PATH": eventPath},
			event: `{"pull_request":{"title":"Add X"}}`,
			git:   "Merge abc into def",
			want:  "Add X",
		},
		{
			name:  "null pull_request in the payload is not a pull request",
			env:   map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": eventPath},
			event: `{"pull_request":null}`,
			git:   "from git",
			want:  "from git", wantGit: true,
		},
		{name: "QF_COMMIT_MESSAGE wins on a pull request", env: map[string]string{"QF_COMMIT_MESSAGE": "mine", "BITBUCKET_PR_ID": "12"}, git: "git", want: "mine"},
		{name: "Azure non-PR build still uses its variable", env: map[string]string{"BUILD_REASON": "IndividualCI", "BUILD_SOURCEVERSIONMESSAGE": "fix: z"}, want: "fix: z"},
		{name: "blank values are ignored", env: map[string]string{"QF_COMMIT_MESSAGE": "  \n", "CI_COMMIT_TITLE": "fix: t"}, want: "fix: t"},
		{name: "opt-out beats QF_COMMIT_MESSAGE", env: map[string]string{"QF_NO_COMMIT_MESSAGE": "true", "QF_COMMIT_MESSAGE": "mine", "CI_COMMIT_TITLE": "t"}, git: "git", want: ""},
		{name: "opt-out accepts 1", env: map[string]string{"QF_NO_COMMIT_MESSAGE": "1", "QF_COMMIT_MESSAGE": "mine"}, git: "git", want: ""},
		{name: "opt-out set to false changes nothing", env: map[string]string{"QF_NO_COMMIT_MESSAGE": "false", "QF_COMMIT_MESSAGE": "mine"}, want: "mine"},
		{name: "Jenkins change request uses CHANGE_TITLE", env: map[string]string{"CHANGE_ID": "12", "CHANGE_TITLE": "Add X"}, git: "git", want: "Add X"},
		{name: "Jenkins change request with a blank CHANGE_TITLE sends nothing", env: map[string]string{"CHANGE_ID": "12", "CHANGE_TITLE": " "}, git: "git", want: ""},
		{name: "CHANGE_TITLE without CHANGE_ID is ignored", env: map[string]string{"CHANGE_TITLE": "Add X"}, git: "from git", want: "from git", wantGit: true},
		{
			name:  "head_commit of another commit is not used when the commit was overridden",
			env:   map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": eventPath},
			event: `{"head_commit":{"id":"other","message":"hc"}}`,
			git:   "from git", want: "from git", wantGit: true,
		},
		{
			name:  "head_commit without an id is not trusted when the commit is known",
			env:   map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": eventPath},
			event: `{"head_commit":{"message":"hc"}}`,
			git:   "from git", want: "from git", wantGit: true,
		},
		{
			name: "synthetic merge commit from git is dropped",
			git:  "Merge aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa into bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n", want: "", wantGit: true,
		},
		{
			name: "synthetic merge commit after leading blank lines is dropped",
			git:  "\n\nMerge aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa into bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", want: "", wantGit: true,
		},
		{name: "old-style synthetic merge commit is dropped", git: "Merge commit 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'\n", want: "", wantGit: true},
		{name: "human pull request merge names the launch", git: "Merge pull request #12 from o/branch\n\nAdd X", want: "Merge pull request #12 from o/branch\n\nAdd X", wantGit: true},
		{name: "human branch merge names the launch", git: "Merge branch 'x' into 'main'", want: "Merge branch 'x' into 'main'", wantGit: true},
		{name: "short hex merge shape names the launch", git: "Merge abc into def", want: "Merge abc into def", wantGit: true},
		{name: "oversized message is cut on a rune boundary", env: map[string]string{"QF_COMMIT_MESSAGE": strings.Repeat("a", 4095) + "é" + "tail"}, want: strings.Repeat("a", 4095)},
		{name: "message of exactly the cap is kept", env: map[string]string{"QF_COMMIT_MESSAGE": strings.Repeat("a", 4096)}, want: strings.Repeat("a", 4096)},
		{name: "nothing anywhere", want: "", wantGit: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := func(k string) string { return tc.env[k] }
			readFile := func(p string) ([]byte, error) {
				if p != eventPath || tc.event == "" {
					return nil, errors.New("not found")
				}
				return []byte(tc.event), nil
			}
			gitCalled := false
			gitMessage := func(sha string) string {
				gitCalled = true
				if sha != "abc123" {
					t.Errorf("git asked for %q, want abc123", sha)
				}
				return tc.git
			}
			if got := detectCommitMessage(env, readFile, gitMessage, "abc123"); got != tc.want {
				t.Errorf("message = %q, want %q", got, tc.want)
			}
			if tc.wantGit && !gitCalled {
				t.Error("git was not consulted")
			}
			if !tc.wantGit && gitCalled {
				t.Error("git was consulted but must be skipped")
			}
		})
	}
}

func TestDetectCommitMessage_NoCommitSkipsGit(t *testing.T) {
	got := detectCommitMessage(
		func(string) string { return "" },
		func(string) ([]byte, error) { return nil, errors.New("none") },
		func(string) string { t.Error("git called without a commit"); return "x" },
		"",
	)
	if got != "" {
		t.Errorf("message = %q, want empty", got)
	}
}
