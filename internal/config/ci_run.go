package config

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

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
	run := domain.CIRun{URL: "https://github.com/" + repo + "/actions/runs/" + id, Job: jobName(env)}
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

// jobName is QF_JOB_NAME, else the job's id. GitHub tells a job neither its display name nor
// its matrix, so all jobs of a matrix have one id. Qualflare's action passes the matrix in
// QF_MATRIX, and its values follow the id as in GitHub's default name: e2e (webkit, 1).
func jobName(env func(string) string) string {
	if name := strings.TrimSpace(env("QF_JOB_NAME")); name != "" {
		return name
	}
	id := env("GITHUB_JOB")
	if values := matrixValues(env("QF_MATRIX")); id != "" && len(values) > 0 {
		return id + " (" + strings.Join(values, ", ") + ")"
	}
	return id
}

// matrixValues are the texts, numbers and booleans of a JSON object, in its order. Anything
// else in it is left out, and text that is no object has none.
func matrixValues(matrix string) []string {
	dec := json.NewDecoder(strings.NewReader(matrix))
	dec.UseNumber()
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	var values []string
	for dec.More() {
		var value any
		if _, err := dec.Token(); err != nil { // the key
			return nil
		}
		if err := dec.Decode(&value); err != nil {
			return nil
		}
		switch v := value.(type) {
		case string:
			if v = strings.TrimSpace(v); v != "" {
				values = append(values, v)
			}
		case json.Number:
			values = append(values, v.String())
		case bool:
			values = append(values, strconv.FormatBool(v))
		}
	}
	return values
}
