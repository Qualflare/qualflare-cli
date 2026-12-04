package git

import (
	"context"
	"os/exec"
	"strings"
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
	// Launch via the absolute path LookPath resolved rather than the bare name, so the
	// binary is located once instead of being re-resolved against $PATH by exec. A CLI
	// must still honour the user's PATH here — hardcoding /usr/bin/git would break
	// Homebrew, asdf, nix, and Windows.
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	out, err := exec.CommandContext(ctx, gitPath, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// CommitMessage returns the full message of the commit sha, or "" on any error
// (not a repo, unknown commit, git missing, timeout).
func CommitMessage(ctx context.Context, sha string) string {
	// A sha read from the environment must not be parsed by git as an option.
	if sha == "" || strings.HasPrefix(sha, "-") {
		return ""
	}
	return run(ctx, commitMessageArgs(sha)...)
}

// commitMessageArgs: the trailing "--" makes sha a revision, never a pathspec, and
// --no-show-signature keeps signature lines out of the output.
func commitMessageArgs(sha string) []string {
	return []string{"log", "-1", "--no-show-signature", "--format=%B", sha, "--"}
}
