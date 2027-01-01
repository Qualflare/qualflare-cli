package config

import (
	"regexp"
	"strconv"

	"qualflare-cli/internal/core/domain"
)

var (
	githubRepository = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	positiveNumber   = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)
	pullRequestRef   = regexp.MustCompile(`^refs/pull/([1-9][0-9]*)/`)
)

// DetectCIRun reads the run this command runs in, so that a report of any format can lead
// back to it and to its pull request. Only GitHub Actions on github.com: that is where
// Qualflare comments on a pull request, and other servers address their runs differently.
func DetectCIRun(env func(string) string, readFile func(string) ([]byte, error)) domain.CIRun {
	repo, id := env("GITHUB_REPOSITORY"), env("GITHUB_RUN_ID")
	if env("GITHUB_ACTIONS") != "true" || env("GITHUB_SERVER_URL") != "https://github.com" ||
		!githubRepository.MatchString(repo) || !positiveNumber.MatchString(id) {
		return domain.CIRun{}
	}
	run := domain.CIRun{URL: "https://github.com/" + repo + "/actions/runs/" + id}
	// A re-run keeps the run's id. The first attempt keeps the plain address, which every
	// reporter writes.
	if attempt := env("GITHUB_RUN_ATTEMPT"); positiveNumber.MatchString(attempt) && attempt != "1" {
		run.Attempt = attempt
	}
	if pr := readGitHubEvent(env, readFile).PullRequest; pr != nil && pr.Number > 0 {
		run.PRNumber = pr.Number
	} else if m := pullRequestRef.FindStringSubmatch(env("GITHUB_REF")); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 32); err == nil {
			run.PRNumber = int32(n)
		}
	}
	return run
}
