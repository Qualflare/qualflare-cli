package cli

import (
	"errors"
	"fmt"
	"qualflare-cli/internal/auth"

	"github.com/spf13/cobra"
)

func (c *CLI) createLogoutCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "logout <identifier>",
		Short: "Remove saved credentials for an identifier",
		Long: `Remove the credentials saved under an identifier. For a browser sign-in, qf
then asks the server to revoke it; if that fails it warns, and the local
credentials stay removed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			// Read and delete under the lock, so the refresh token revoked is
			// the one on disk now, not one another qf process has since
			// rotated; once deleted, no process can rotate it again. The
			// revocation (a network call) runs after the lock is released.
			var removed auth.Identifier
			err := c.updateLocked(cmd.Context(), func(s *auth.Store) error {
				entry, ok := s.Entry(id)
				if !ok {
					return auth.ErrNotFound
				}
				removed = entry
				return s.Delete(id)
			})
			if errors.Is(err, auth.ErrNotFound) {
				return fmt.Errorf("identifier %q not found (run `qf projects` to list)", id)
			}
			if err != nil {
				return err
			}
			if err := revokeSignIn(cmd.Context(), removed); err != nil {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: could not revoke the sign-in for %q on the server (%v); it was removed here anyway.\n", id, err)
			}
			c.printSuccess("Removed identifier %q.", id)
			return nil
		},
	}
}
