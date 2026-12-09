package cli

import (
	"net/url"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// API-05: newListCommand must wire the shared page/sort flags for every list command
// and layer the resource-specific filters on top, while the unpaginated variant omits
// --page. This locks the shared scaffolding so a future edit can't silently drop a flag.
func TestNewListCommand_WiresFlags(t *testing.T) {
	c := &CLI{}

	var severity []string
	paginated := c.newListCommand(listSpec{
		short:     "List things",
		paginated: true,
		registerFilters: func(lc *cobra.Command) {
			lc.Flags().StringSliceVar(&severity, "severity", nil, "")
		},
		buildRequest: func(_ *cobra.Command, _ url.Values) (string, error) { return "/things", nil },
	})
	for _, name := range []string{"page", "sort-by", "sort-desc", "severity"} {
		if paginated.Flags().Lookup(name) == nil {
			t.Errorf("paginated list command missing --%s", name)
		}
	}

	unpaginated := c.newListCommand(listSpec{
		short:        "List sub-things",
		paginated:    false,
		buildRequest: func(_ *cobra.Command, _ url.Values) (string, error) { return "/sub", nil },
	})
	if unpaginated.Flags().Lookup("page") != nil {
		t.Error("unpaginated list command must not register --page")
	}
	for _, name := range []string{"sort-by", "sort-desc"} {
		if unpaginated.Flags().Lookup(name) == nil {
			t.Errorf("unpaginated list command missing --%s", name)
		}
	}
}

// TestListCommands_PreserveFilters (API-05 regression) asserts every converted resource
// command still exposes exactly the flags it did before the shared-builder refactor —
// so the extraction didn't silently drop a filter from any of the seven commands.
func TestListCommands_PreserveFilters(t *testing.T) {
	c := &CLI{}
	tests := []struct {
		name string
		cmd  *cobra.Command
		want []string
	}{
		{"clusters", c.createClustersCommand(), []string{"page", "sort-by", "sort-desc", "severity"}},
		{"defects", c.createDefectsCommand(), []string{"page", "sort-by", "sort-desc", "severity", "status"}},
		{"launches", c.createLaunchesCommand(), []string{"page", "sort-by", "sort-desc", "milestone", "environment"}},
		{"milestones", c.createMilestonesCommand(), []string{"page", "sort-by", "sort-desc", "query"}},
		{"suites", c.createSuitesCommand(), []string{"page", "sort-by", "sort-desc", "query"}},
		{"plans", c.createPlansCommand(), []string{"page", "sort-by", "sort-desc", "query"}},
		// cases is the unpaginated, suite-scoped one: no --page (SYNC-08), has --suite.
		{"cases", c.createCasesCommand(), []string{"sort-by", "sort-desc", "suite", "query", "state", "priority"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var list *cobra.Command
			for _, sub := range tt.cmd.Commands() {
				if sub.Name() == "list" {
					list = sub
				}
			}
			if list == nil {
				t.Fatalf("%s has no 'list' subcommand", tt.name)
			}
			for _, f := range tt.want {
				if list.Flags().Lookup(f) == nil {
					t.Errorf("%s list: missing --%s", tt.name, f)
				}
			}
			// cases must NOT have --page (its endpoint is unpaginated).
			if tt.name == "cases" && list.Flags().Lookup("page") != nil {
				t.Error("cases list must not expose --page")
			}
		})
	}
}

// helpOutput runs cmd with args (ending in --help) and returns what cobra printed.
func helpOutput(t *testing.T, cmd *cobra.Command, args ...string) string {
	t.Helper()
	var out strings.Builder
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("%v = %v", args, err)
	}
	return out.String()
}

// CLI-016: --page 0 used to be dropped silently, so a script looping over pages got
// page 1 forever. A set --page outside 1..1000 is an error and nothing is requested.
func TestList_PageZeroRejected(t *testing.T) {
	c, api := newAPICLI(t)
	err := run(t, c.createLaunchesCommand(), "list", "--page", "0")
	if err == nil || err.Error() != "--page must be between 1 and 1000, got 0" {
		t.Fatalf("launches list --page 0 = %v, want the --page range error", err)
	}
	if api.calls != 0 {
		t.Errorf("api called %d times, want 0", api.calls)
	}
}

func TestList_PageOutOfRangeRejected(t *testing.T) {
	for _, page := range []string{"-1", "1001"} {
		t.Run(page, func(t *testing.T) {
			c, api := newAPICLI(t)
			err := run(t, c.createLaunchesCommand(), "list", "--page", page)
			want := "--page must be between 1 and 1000, got " + page
			if err == nil || err.Error() != want {
				t.Fatalf("launches list --page %s = %v, want %q", page, err, want)
			}
			if api.calls != 0 {
				t.Errorf("api called %d times, want 0", api.calls)
			}
		})
	}
}

func TestList_PageSentOnlyWhenSet(t *testing.T) {
	c, api := newAPICLI(t)
	if err := run(t, c.createLaunchesCommand(), "list", "--page", "2"); err != nil {
		t.Fatalf("launches list --page 2 = %v", err)
	}
	if got := api.params["page"]; len(got) != 1 || got[0] != "2" {
		t.Errorf("page params = %q, want [2]", got)
	}

	c2, api2 := newAPICLI(t)
	if err := run(t, c2.createLaunchesCommand(), "list"); err != nil {
		t.Fatalf("launches list = %v", err)
	}
	if _, ok := api2.params["page"]; ok {
		t.Errorf("page sent without --page: %q", api2.params["page"])
	}
}

// CLI-016: a computed negative or zero milestone used to return unfiltered launches.
func TestLaunches_MilestoneNegativeRejected(t *testing.T) {
	for _, m := range []string{"-3", "0"} {
		t.Run(m, func(t *testing.T) {
			c, api := newAPICLI(t)
			err := run(t, c.createLaunchesCommand(), "list", "--milestone", m)
			want := "--milestone must be 1 or greater, got " + m
			if err == nil || err.Error() != want {
				t.Fatalf("launches list --milestone %s = %v, want %q", m, err, want)
			}
			if api.calls != 0 {
				t.Errorf("api called %d times, want 0", api.calls)
			}
		})
	}
}

func TestLaunches_EnvironmentRepeatedAndComma(t *testing.T) {
	c, api := newAPICLI(t)
	if err := run(t, c.createLaunchesCommand(), "list", "--environment", "a,b", "--environment", "c"); err != nil {
		t.Fatalf("launches list = %v", err)
	}
	if got := api.params.Encode(); got != "environments=a&environments=b&environments=c" {
		t.Errorf("query = %q, want environments=a&environments=b&environments=c", got)
	}
}

// CLI-016: --sort-by is not validated client-side (the server and docs stay the source
// of truth), but each list command's help names the fields its endpoint accepts.
func TestListHelp_ShowsSortFields(t *testing.T) {
	tests := []struct {
		name   string
		cmd    func(c *CLI) *cobra.Command
		fields string
	}{
		{"suites", (*CLI).createSuitesCommand, "seq, name, priority, caseCount, teamName, coverageScore, createdAt, updatedAt"},
		{"cases", (*CLI).createCasesCommand, "seq, name, createdAt, updatedAt, flakyScore, position"},
		{"plans", (*CLI).createPlansCommand, "seq, name, description"},
		{"launches", (*CLI).createLaunchesCommand, "seq, branch, platform, os, milestone, environment, language, browser, createdAt, updatedAt"},
		{"defects", (*CLI).createDefectsCommand, "seq, name, severity, status, category, environment, createdAt, updatedAt"},
		{"clusters", (*CLI).createClustersCommand, "failureCount, firstSeenAt, lastSeenAt, severity, label"},
		{"milestones", (*CLI).createMilestonesCommand, "seq, name, duesAt, createdAt, updatedAt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := helpOutput(t, tt.cmd(&CLI{}), "list", "--help")
			if want := "Sort by field: " + tt.fields; !strings.Contains(out, want) {
				t.Errorf("%s list --help lacks %q:\n%s", tt.name, want, out)
			}
		})
	}
}

// CLI-016: the environment filter matches the UID, not the name, so the help says so
// and the example no longer passes a name. The Example lives on the parent "launches"
// command (see ledger F21). Launch JSON carries the UID as environmentUid since
// api-service !1492, so the help points there instead of saying the JSON lacks it.
func TestLaunchesHelp_EnvironmentSaysUID(t *testing.T) {
	parent := helpOutput(t, (&CLI{}).createLaunchesCommand(), "--help")
	if !strings.Contains(parent, "<environment-uid>") {
		t.Errorf("launches --help lacks <environment-uid>:\n%s", parent)
	}
	if strings.Contains(parent, "--environment prod") {
		t.Errorf("launches --help still shows --environment prod:\n%s", parent)
	}

	list := helpOutput(t, (&CLI{}).createLaunchesCommand(), "list", "--help")
	if !strings.Contains(list, "environment UID") {
		t.Errorf("launches list --help lacks \"environment UID\":\n%s", list)
	}
	if !strings.Contains(list, "environmentUid") {
		t.Errorf("launches list --help does not name the environmentUid field:\n%s", list)
	}
	if strings.Contains(list, "environmentId only") {
		t.Errorf("launches list --help still says launch JSON lacks the UID:\n%s", list)
	}
}
