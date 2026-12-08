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
				"Filter by environment UID (not the name: launch JSON shows environmentName and environmentId only; use the UID from the project's environment settings)")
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
		Short: "Get launch details",
		Long:  "Get details for a specific test launch.",
		Example: `  # Get launch by sequence number
  qf <id> launch get 10`,
	}

	getCmd := c.newDetailCommand("get <seq>", "Get a launch by sequence number", apiV1+"/launch/%s")

	cmd.AddCommand(getCmd)
	return cmd
}
