package cli

import (
	"testing"

	"github.com/spf13/pflag"

	"qualflare-cli/internal/auth"
)

// Every flat command and alias at the root must be a reserved identifier:
// otherwise `qf login <name>` saves a project that the command shadows, and
// QF_TOKEN's unsaved-identifier lookup (envIdentifier) can never reach it.
// Adding a flat command without reserving its names fails here.
//
// envIdentifier also depends on every root persistent flag being boolean (it
// takes the first two non-flag args as identifier and command), so a
// value-taking root flag fails here too.
func TestReservedNamesCoverEveryRootCommand(t *testing.T) {
	t.Setenv("QF_TOKEN", "")
	root := newRootCLI(t, nil).CreateRootCommandFor(nil)

	cmds := root.Commands()
	if len(cmds) == 0 {
		t.Fatal("root has no commands")
	}
	for _, cmd := range cmds {
		for _, name := range append([]string{cmd.Name()}, cmd.Aliases...) {
			if err := auth.Validate(name); err == nil {
				t.Errorf("root command name %q is not reserved: add it to reservedNames in internal/auth/identifier.go", name)
			}
		}
	}

	root.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Value.Type() != "bool" {
			t.Errorf("root persistent flag --%s takes a %s value; envIdentifier's first-non-flag rule assumes boolean root flags", f.Name, f.Value.Type())
		}
	})
}
