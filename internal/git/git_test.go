package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestDetect_insideRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run("init", "-b", "main", dir)
	run("-C", dir, "commit", "--allow-empty", "-m", "init")

	// Change working dir to the temp repo so the helpers pick it up.
	orig, _ := os.Getwd()
	defer os.Chdir(orig) //nolint:errcheck
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	branch := DetectBranch(ctx)
	if branch == "" {
		t.Error("DetectBranch returned empty string inside a repo")
	}

	commit := DetectCommit(ctx)
	if commit == "" {
		t.Error("DetectCommit returned empty string inside a repo")
	}
	if len(commit) != 40 {
		t.Errorf("DetectCommit = %q; want 40-char SHA", commit)
	}
}

func TestDetect_outsideRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// Use a temp dir that is not a git repo.
	dir := t.TempDir()
	// Write a sentinel file so dir is definitely not inside any parent repo.
	if err := os.WriteFile(filepath.Join(dir, ".git-no"), nil, 0o600); err != nil {
		t.Fatal(err) // a silently failed setup write would make this test assert nothing
	}

	orig, _ := os.Getwd()
	defer os.Chdir(orig) //nolint:errcheck
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if got := DetectBranch(ctx); got != "" {
		t.Errorf("DetectBranch = %q outside repo; want empty", got)
	}
	if got := DetectCommit(ctx); got != "" {
		t.Errorf("DetectCommit = %q outside repo; want empty", got)
	}
}

func TestCommitMessage(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	// A developer's global hooks, signing or template settings must not fail this test.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "git", "init", "-b", "main", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	cmd = exec.CommandContext(t.Context(), "git", "-C", dir, "commit", "--allow-empty", "-m", "fix: subject", "-m", "the body")
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}

	orig, _ := os.Getwd()
	defer os.Chdir(orig) //nolint:errcheck
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if got, want := CommitMessage(ctx, DetectCommit(ctx)), "fix: subject\n\nthe body"; got != want {
		t.Errorf("CommitMessage = %q, want %q", got, want)
	}
	// "--all" would print the repository's messages if git parsed it as an option;
	// "--output=x" would write a file.
	for _, sha := range []string{"", "0000000000000000000000000000000000000000", "--all", "--output=x"} {
		if got := CommitMessage(ctx, sha); got != "" {
			t.Errorf("CommitMessage(%q) = %q, want empty", sha, got)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); err == nil {
		t.Error("CommitMessage(--output=x) wrote a file: the sha was parsed as an option")
	}
}

func TestCommitMessageArgs(t *testing.T) {
	got := commitMessageArgs("abc123")
	want := []string{"log", "-1", "--no-show-signature", "--format=%B", "abc123", "--"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args = %v, want %v", got, want)
	}
}

func TestCommitMessageCmd_BoundsLazyFetch(t *testing.T) {
	cmd := commitMessageCmd(context.Background(), "/usr/bin/git", "abc123")
	for _, want := range []string{"GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"} {
		if !slices.Contains(cmd.Env, want) {
			t.Errorf("env lacks %s", want)
		}
	}
	if cmd.WaitDelay <= 0 {
		t.Error("WaitDelay is zero: a lazy-fetch child holding the pipes would not be bounded")
	}
}

// TestCommitMessage_ReturnsWhenGitChildHoldsThePipes: a git that leaves a child
// holding stdout (a lazy fetch) must not outlive the context by more than WaitDelay.
func TestCommitMessage_ReturnsWhenGitChildHoldsThePipes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep 5 &\nsleep 5\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil { //nolint:gosec // test stub must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got := CommitMessage(ctx, "abc123"); got != "" {
		t.Errorf("CommitMessage = %q, want empty", got)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("CommitMessage took %v, want it bounded near the timeout", d)
	}
}
