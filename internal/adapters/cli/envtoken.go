package cli

import (
	"fmt"
	"net/url"
	"strings"

	"qualflare-cli/internal/auth"

	"github.com/spf13/cobra"
)

// envRejectedHint is the 401 hint while QF_TOKEN is the token sent: signing in
// again would not help, since QF_TOKEN still wins over the store.
const envRejectedHint = "QF_TOKEN was rejected; check that the secret is a current token for this project"

// useEnvToken selects QF_TOKEN for cmd, run under id, when it is set. It
// overrides a saved entry of the same name: no refresh, no issuer or endpoint
// check, and no refresh-and-retry on a 401 (RetryUnauthorized). The token
// stays in memory. It reports whether QF_TOKEN was selected.
//
// Two notices go to stderr, each once per CLI and only for a command that
// calls the API (callsNoAPI: validate, collect --dry-run send nothing, so they
// leave both for the next command that does): that QF_TOKEN replaces a saved
// sign-in of the same name, and that the token is being sent to a non-default
// endpoint.
func (c *CLI) useEnvToken(cmd *cobra.Command, id string) bool {
	if c.config.EnvToken == "" {
		return false
	}
	c.activeID = id
	c.envTokenActive = true
	c.config.SetAPIKey(c.config.EnvToken)
	if callsNoAPI(cmd) {
		return true
	}
	if !c.envOverrideWarned && c.store.Has(id) {
		c.envOverrideWarned = true
		c.warn(fmt.Sprintf("using QF_TOKEN from the environment instead of the saved sign-in for %q", id))
	}
	if !c.envEndpointWarned && !c.config.UsesDefaultEndpoint() {
		c.envEndpointWarned = true
		c.warn("QF_TOKEN is being sent to " + origin(c.config.GetAPIEndpoint()) +
			" (QF_API_URL is not the default endpoint)")
	}
	return true
}

// envIdentifier returns the identifier to register for args with QF_TOKEN set
// and no saved entry, or "" for none. args is the argv after "qf".
//
// The rule depends on every root flag being boolean: the first argument that
// does not start with "-" is then the first positional one, never a flag's
// value. The identifier is that argument, taken only when it is a valid
// identifier, not saved, not a built-in command, and followed by a project
// command (collect, suites, ...). So `qf collect r.xml` keeps the normal
// unknown-identifier error instead of running as project "collect".
func (c *CLI) envIdentifier(root *cobra.Command, args []string) string {
	if c.config.EnvToken == "" {
		return ""
	}
	var positional []string
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			if len(positional) == 2 {
				break
			}
		}
	}
	if len(positional) < 2 {
		return ""
	}
	id, sub := positional[0], positional[1]
	if auth.Validate(id) != nil || c.store.Has(id) || namesCommand(root.Commands(), id) ||
		!namesCommand(c.buildAuthedSubtree(), sub) {
		return ""
	}
	return id
}

// namesCommand reports whether name is the name or an alias of one of cmds.
func namesCommand(cmds []*cobra.Command, name string) bool {
	for _, cmd := range cmds {
		if cmd.Name() == name || cmd.HasAlias(name) {
			return true
		}
	}
	return false
}

// origin returns the scheme and host of an endpoint URL, or the URL as it is
// when it does not parse.
func origin(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return endpoint
	}
	return u.Scheme + "://" + u.Host
}
