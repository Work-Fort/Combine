package admin

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// newPolicyCmd returns offline policy maintenance commands that write the
// database directly, for bootstrap and recovery.
func newPolicyCmd() *cobra.Command {
	policyCmd := &cobra.Command{
		Use:   "policy",
		Short: "Offline authorization policy maintenance",
	}

	var note string
	importCmd := &cobra.Command{
		Use:                "import <policy-file|->",
		Short:              "Import a HuJSON policy into the database",
		Args:               cobra.ExactArgs(1),
		PersistentPreRunE:  cmd.ChainedInitBackendContext,
		PersistentPostRunE: cmd.CloseStoreContext,
		RunE: func(c *cobra.Command, args []string) error {
			ctx := c.Context()
			var (
				data []byte
				err  error
			)
			if args[0] == "-" {
				data, err = io.ReadAll(c.InOrStdin())
			} else {
				data, err = os.ReadFile(args[0])
			}
			if err != nil {
				return fmt.Errorf("read policy: %w", err)
			}
			pol, err := policy.Parse(data)
			if err != nil {
				return err
			}
			if len(config.FromContext(ctx).BootstrapAdmins) == 0 && !pol.HasAdminGrant() {
				return fmt.Errorf("refusing a policy that grants policy:admin to nobody without a bootstrap admin")
			}
			store := domain.StoreFromContext(ctx)
			base, err := store.GetLatestPolicyRevisionNumber(ctx)
			if err != nil {
				return fmt.Errorf("read policy revision: %w", err)
			}
			rev, err := policy.Save(ctx, store, pol, base, "offline-admin", note)
			if err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "imported policy revision %d (sha256 %s)\n", rev.Revision, rev.SHA256)
			return nil
		},
	}
	importCmd.Flags().StringVar(&note, "note", "", "Note recorded on the new revision")

	policyCmd.AddCommand(importCmd)
	return policyCmd
}
