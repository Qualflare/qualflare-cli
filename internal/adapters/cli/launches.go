package cli

import (
	"fmt"
	"net/url"
	"strconv"

	"github.com/spf13/cobra"
)

func (c *CLI) createLaunchesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "launches",
		Short: "List test launches",
		Long:  "List test execution launches in the project.",
		Example: `  # List all launches
  qf <id> launches list

  # Filter by milestone
  qf <id> launches list --milestone 3

  # Filter by environment UID (from the project's environment settings)
  qf <id> launches list --environment <environment-uid>`,
	}

	var (
		milestoneSeq int
		environments []string
	)
	cmd.AddCommand(c.newListCommand(listSpec{
		short:      "List test launches",
		paginated:  true,
		sortFields: []string{"seq", "branch", "platform", "os", "milestone", "environment", "language", "browser", "createdAt", "updatedAt"},
		registerFilters: func(lc *cobra.Command) {
			lc.Flags().IntVar(&milestoneSeq, "milestone", 0, "Filter by milestone sequence number")
			lc.Flags().StringSliceVar(&environments, "environment", nil,
				"Filter by environment UID, not the name (launch JSON shows it as environmentUid; it is also in the project's environment settings)")
		},
		buildRequest: func(cmd *cobra.Command, params url.Values) (string, error) {
			// A set milestone below 1 is an error, not "no filter" (CLI-016).
			if cmd.Flags().Changed("milestone") {
				if milestoneSeq < 1 {
					return "", fmt.Errorf("--milestone must be 1 or greater, got %d", milestoneSeq)
				}
				params.Set("milestone", strconv.Itoa(milestoneSeq))
			}
			addSliceParam(params, "environments", environments)
			return apiV1 + "/launches", nil
		},
	}))
	return cmd
}

func (c *CLI) createLaunchCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "launch",
		Short: "Get launch details and failed tests",
		Long:  "Get details for a specific test launch, or the tests that failed in it.",
		Example: `  # Get launch by sequence number
  qf <id> launch get 10

  # List the tests that failed in it, with their file and error
  qf <id> launch failures 10

  # Print a short Markdown report of it
  qf <id> launch summary 10`,
	}

	getCmd := c.newDetailCommand("get <seq>", "Get a launch by sequence number", apiV1+"/launch/%s")

	cmd.AddCommand(getCmd, c.createLaunchFailuresCommand(), c.createLaunchSummaryCommand())
	return cmd
}

// createLaunchFailuresCommand lists the failed tests of one launch. It is not a
// newListCommand: the server keeps one fixed order, so there is nothing to sort by.
func (c *CLI) createLaunchFailuresCommand() *cobra.Command {
	var page int
	cmd := &cobra.Command{
		Use:   "failures <seq>",
		Short: "List the failed tests of a launch and why they failed",
		Long: "List the tests of a launch that ended as failed, error, timeout or aborted, 20 per page, flaky ones last.\n" +
			"Each has its suite, name, tags and error, and its file and line when the report recorded them.\n" +
			"When the report names a browser, browser is where the test failed, and passedIn lists the other\n" +
			"browsers where it passed in this launch.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params := url.Values{}
			if err := addPagination(params, page, cmd.Flags().Changed("page")); err != nil {
				return err
			}
			return c.fetchAndPrint(fmt.Sprintf(apiV1+"/launch/%s/failures", pathArg(args[0])), params)
		},
	}
	cmd.Flags().IntVar(&page, "page", 0, "Page number")
	return cmd
}
