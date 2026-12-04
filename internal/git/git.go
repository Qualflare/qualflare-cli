package git

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// DetectBranch returns the current git branch name, or "" when the working
// directory is not inside a git repo, HEAD is detached, or git is unavailable.
func DetectBranch(ctx context.Context) string {
	out := run(ctx, "symbolic-ref", "--short", "-q", "HEAD")
	if out == "HEAD" {
		return ""
	}
	return out
}

// DetectCommit returns the full SHA of the HEAD commit, or "" on any error.
func DetectCommit(ctx context.Context) string {
	return run(ctx, "rev-parse", "HEAD")
}

func run(ctx context.Context, args ...string) string {
	gitPath, err := lookPath()
	if err != nil {
		return ""
	}
	return output(exec.CommandContext(ctx, gitPath, args...))
}

// lookPath launches git via the absolute path LookPath resolved rather than the bare
// name, so the binary is located once instead of being re-resolved against $PATH by
// exec. A CLI must still honour the user's PATH here — hardcoding /usr/bin/git would
// break Homebrew, asdf, nix, and Windows.
func lookPath() (string, error) {
	return exec.LookPath("git")
}

func output(cmd *exec.Cmd) string {
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// commitMessageWaitDelay bounds how long Output waits for git's pipes after the
// context ends: in a partial clone a lazy fetch child can hold them open, and git
// older than 2.45 ignores GIT_NO_LAZY_FETCH.
const commitMessageWaitDelay = 500 * time.Millisecond

// commitMessageCmd builds the git command for CommitMessage: no lazy fetch of a
// missing commit, no credential prompt, and a bounded wait after cancellation.
func commitMessageCmd(ctx context.Context, gitPath, sha string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, gitPath, commitMessageArgs(sha)...)
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = commitMessageWaitDelay
	return cmd
}

// CommitMessage returns the full message of the commit sha, or "" on any error
// (not a repo, unknown commit, git missing, timeout).
func CommitMessage(ctx context.Context, sha string) string {
	// A sha read from the environment must not be parsed by git as an option.
	if sha == "" || strings.HasPrefix(sha, "-") {
		return ""
	}
	gitPath, err := lookPath()
	if err != nil {
		return ""
	}
	return output(commitMessageCmd(ctx, gitPath, sha))
}

// commitMessageArgs: the trailing "--" makes sha a revision, never a pathspec, and
// --no-show-signature keeps signature lines out of the output.
func commitMessageArgs(sha string) []string {
	return []string{"log", "-1", "--no-show-signature", "--format=%B", sha, "--"}
}
