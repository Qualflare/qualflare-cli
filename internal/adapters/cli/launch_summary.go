package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"qualflare-cli/internal/config"
	"qualflare-cli/internal/github"
	"qualflare-cli/internal/launchreport"
)

const (
	// maxFailurePages bounds the pages read to name every browser a test failed in.
	maxFailurePages = 10
	// commentTimeout is how long GitHub may take in total.
	commentTimeout = time.Minute
)

// createLaunchSummaryCommand prints one launch as Markdown and can put it on a pull request.
func (c *CLI) createLaunchSummaryCommand() *cobra.Command {
	var (
		comment bool
		name    string
	)
	cmd := &cobra.Command{
		Use:   "summary <seq>",
		Short: "Print a launch as a short Markdown report",
		Long: "Print a launch as a short Markdown report: the counts, the first " + strconv.Itoa(launchreport.MaxTests) + " failed tests with their browsers, and the link.\n" +
			"It has no error texts, because they can hold private data.\n\n" +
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
			return c.runLaunchSummary(cmd.Context(), args[0], comment, name)
		},
	}
	cmd.Flags().BoolVar(&comment, "github-comment", false, "Also write or update a comment on the pull request of this GitHub Actions job")
	cmd.Flags().StringVar(&name, "comment-name", "", "Keep a separate comment under this name, for example for each job of a matrix")
	return cmd
}

func (c *CLI) runLaunchSummary(ctx context.Context, seq string, comment bool, name string) error {
	if c.config.GetAPIKey() == "" {
		return errors.New(config.NoTokenMessage)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	readCtx, cancel := context.WithTimeout(ctx, c.config.GetTimeout())
	defer cancel()
	launch, failures, err := c.readLaunchReport(readCtx, seq)
	if err != nil {
		return err
	}

	job, jobErr := github.JobFromEnv(os.Getenv, os.ReadFile)
	report := launchreport.Markdown(launch, failures, job.HeadCommit(launch.Commit))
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
		body += "\n" + launchreport.Code(label) + "\n"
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

// warnJob warns on stderr, in the form GitHub Actions shows on the run's page when it runs there.
func (c *CLI) warnJob(message string) {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		message = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(message)
		fmt.Fprintf(os.Stderr, "::warning title=Qualflare::%s\n", message)
		return
	}
	c.warn(message)
}

func (c *CLI) readLaunchReport(ctx context.Context, seq string) (launchreport.Launch, []launchreport.Failure, error) {
	var launch launchreport.Launch
	path := fmt.Sprintf(apiV1+"/launch/%s", pathArg(seq))
	data, err := c.apiClient.Get(ctx, path, url.Values{})
	if err != nil {
		return launch, nil, err
	}
	if err := json.Unmarshal(data, &launch); err != nil {
		return launch, nil, fmt.Errorf("could not read the launch: %w", err)
	}
	if launch.Failing() == 0 {
		return launch, nil, nil
	}

	var failures []launchreport.Failure
	for page := 1; page <= maxFailurePages; page++ {
		data, err := c.apiClient.Get(ctx, path+"/failures", url.Values{"page": {strconv.Itoa(page)}})
		if err != nil {
			return launch, nil, err
		}
		var list struct {
			Items  []launchreport.Failure `json:"items"`
			Paging struct {
				Pages int `json:"pages"`
			} `json:"paging"`
		}
		if err := json.Unmarshal(data, &list); err != nil {
			return launch, nil, fmt.Errorf("could not read the failed tests: %w", err)
		}
		failures = append(failures, list.Items...)
		if page >= list.Paging.Pages || !namesBrowser(failures) {
			break // without browsers, the first page already has every test the report names
		}
	}
	return launch, failures, nil
}

func namesBrowser(failures []launchreport.Failure) bool {
	for _, f := range failures {
		if f.Browser != "" {
			return true
		}
	}
	return false
}
