package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"qualflare-cli/internal/config"
	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/github"
	"qualflare-cli/internal/launchreport"
)

const (
	// maxFailurePages bounds the pages read to name every browser a test failed in and to
	// count the new failures.
	maxFailurePages = 10
	// commentTimeout is how long GitHub may take in total.
	commentTimeout = time.Minute
)

// createLaunchSummaryCommand prints one launch as Markdown and can put it on a pull request.
func (c *CLI) createLaunchSummaryCommand() *cobra.Command {
	var (
		comment bool
		name    string
		branch  string
	)
	cmd := &cobra.Command{
		Use:   "summary <seq>",
		Short: "Print a launch as a short Markdown report",
		Long: "Print a launch as a short Markdown report: the counts, the first " + strconv.Itoa(launchreport.MaxTests) + " failed tests with their browsers, and links to them in Qualflare.\n" +
			"It has no error texts, because they can hold private data.\n\n" +
			"Each failed test is compared with its own last results on another branch, in the same browser, so\n" +
			"you can see which failures are new. In a pull request job of GitHub Actions that is the branch the\n" +
			"pull request goes into, elsewhere the launch's own branch, or the one --compare-with names. Only\n" +
			"launches uploaded before this one count.\n\n" +
			"With --github-comment, a GitHub Actions job also puts the report on its pull request. The next run\n" +
			"of the same job updates that comment. The job needs the \"pull-requests: write\" permission and\n" +
			"GITHUB_TOKEN in its environment. A problem with the comment is a warning, never a failed command.",
		Example: `  # Print the report
  qf <id> launch summary 10

  # In a GitHub Actions job: add it to the summary page of the run, and to the pull request
  qf <id> launch summary 10 --github-comment >> "$GITHUB_STEP_SUMMARY"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if name != "" && !comment {
				return errors.New("--comment-name needs --github-comment")
			}
			return c.runLaunchSummary(cmd.Context(), args[0], branch, comment, name)
		},
	}
	cmd.Flags().BoolVar(&comment, "github-comment", false, "Also write or update a comment on the pull request of this GitHub Actions job")
	cmd.Flags().StringVar(&name, "comment-name", "", "Keep a separate comment under this name, for example for each job of a matrix")
	cmd.Flags().StringVar(&branch, "compare-with", "", "The branch to compare the failed tests with, for example main")
	return cmd
}

func (c *CLI) runLaunchSummary(ctx context.Context, seq, branch string, comment bool, name string) error {
	if c.config.GetAPIKey() == "" {
		return errors.New(config.NoTokenMessage)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	readCtx, cancel := context.WithTimeout(ctx, c.config.GetTimeout())
	defer cancel()
	launch, failures, branch, err := c.readLaunchReport(readCtx, seq, branch)
	if err != nil {
		return err
	}

	job, jobErr := github.JobFromEnv(os.Getenv, os.ReadFile)
	report := launchreport.Markdown(launch, failures, job.HeadCommit(launch.Commit), branch)
	if _, err := fmt.Fprint(os.Stdout, report); err != nil {
		return err
	}
	if !comment {
		return nil
	}
	if errors.Is(jobErr, github.ErrNotPullRequest) {
		c.printInfo("No comment: this run is not for a pull request.")
		return nil
	}

	body := report
	label := job.Name()
	if name != "" {
		label = strings.TrimPrefix(label+" / "+name, " / ")
	}
	if label != "" {
		body += "\n" + launchreport.Link(launchreport.Code(label), ciRunURL(config.DetectCIRun(os.Getenv, os.ReadFile))) + "\n"
	}
	commentCtx, cancelComment := context.WithTimeout(ctx, commentTimeout)
	defer cancelComment()
	result, err := job.Upsert(commentCtx, body, c.activeID, name)
	switch {
	case err != nil:
		c.warnJob(fmt.Sprintf("the pull request has no new Qualflare comment: %v", err))
	case result == github.KeptNewer:
		c.printInfo("No comment: a newer run has already written it on pull request #%d.", job.PullRequest())
	case result == github.Updated:
		c.printInfo("Updated the comment on pull request #%d.", job.PullRequest())
	default:
		c.printInfo("Commented on pull request #%d.", job.PullRequest())
	}
	return nil
}

// ciRunURL is the page of the run's attempt, "" outside of GitHub Actions.
func ciRunURL(run domain.CIRun) string {
	if run.URL == "" || run.Attempt == "" {
		return run.URL
	}
	return run.URL + "/attempts/" + run.Attempt
}

// warnJob warns on stderr, in the form GitHub Actions shows on the run's page when it runs there.
func (c *CLI) warnJob(message string) {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		message = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(message)
		fmt.Fprintf(os.Stderr, "::warning title=Qualflare::%s\n", message)
		return
	}
	c.warn(message)
}

// readLaunchReport reads the launch and its failures, compared with a branch: the given one,
// the pull request's target, or the launch's own. It returns the branch it compared with.
func (c *CLI) readLaunchReport(ctx context.Context, seq, branch string) (launchreport.Launch, []launchreport.Failure, string, error) {
	var launch launchreport.Launch
	path := fmt.Sprintf(apiV1+"/launch/%s", pathArg(seq))
	data, err := c.apiClient.Get(ctx, path, url.Values{})
	if err != nil {
		return launch, nil, "", err
	}
	if err := json.Unmarshal(data, &launch); err != nil {
		return launch, nil, "", fmt.Errorf("could not read the launch: %w", err)
	}
	if launch.Failing() == 0 {
		return launch, nil, "", nil
	}

	branch = cmp.Or(branch, os.Getenv("GITHUB_BASE_REF"), launch.Branch)
	failures, err := c.readLaunchFailures(ctx, path, branch)
	if err != nil && branch != "" {
		// The report matters more than the comparison.
		compareErr := err
		branch = ""
		if failures, err = c.readLaunchFailures(ctx, path, ""); err == nil {
			c.warnJob(fmt.Sprintf("the report doesn't say which failures are new: %v", compareErr))
		}
	}
	return launch, failures, branch, err
}

func (c *CLI) readLaunchFailures(ctx context.Context, path, branch string) ([]launchreport.Failure, error) {
	var failures []launchreport.Failure
	for page := 1; page <= maxFailurePages; page++ {
		params := url.Values{"page": {strconv.Itoa(page)}}
		if branch != "" {
			params.Set("compareWith", branch)
		}
		data, err := c.apiClient.Get(ctx, path+"/failures", params)
		if err != nil {
			return nil, err
		}
		var list struct {
			Items  []launchreport.Failure `json:"items"`
			Paging struct {
				Pages int `json:"pages"`
			} `json:"paging"`
		}
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, fmt.Errorf("could not read the failed tests: %w", err)
		}
		failures = append(failures, list.Items...)
		if page >= list.Paging.Pages || !needsEveryPage(failures) {
			break // the first page already has every test the report names
		}
	}
	return failures, nil
}

// needsEveryPage is whether a later page can change what the report says about the first
// tests: their other browsers, or that a later one is new and belongs before them.
func needsEveryPage(failures []launchreport.Failure) bool {
	return slices.ContainsFunc(failures, func(f launchreport.Failure) bool { return f.Browser != "" || f.History != nil })
}
