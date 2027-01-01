package admin

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/runtime"
)

// offlineActor is the recorded author of changes made on the server host.
const offlineActor = "offline-admin"

// offlineSettingActor is the recorded author of settings changed there.
var offlineSettingActor = domain.SettingActor{ID: offlineActor, Name: offlineActor, AuthMethod: "offline"}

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
			rev, warnings, err := policy.Import(ctx, domain.StoreFromContext(ctx), policy.ImportRequest{
				Data: data, Bootstrap: runtime.BootstrapAdmins(ctx), Actor: offlineActor, Note: note,
				Active: func() (policy.Snapshot, error) { return runtime.ResolvePolicy(ctx) },
			})
			if err != nil {
				return err
			}
			for _, w := range warnings {
				fmt.Fprintln(c.ErrOrStderr(), "warning:", w)
			}
			fmt.Fprintf(c.OutOrStdout(), "imported policy revision %d (sha256 %s)\n", rev.Revision, rev.SHA256)
			return nil
		},
	}
	importCmd.Flags().StringVar(&note, "note", "", "Note recorded on the new revision (at most 1024 bytes)")

	policyCmd.AddCommand(importCmd)
	return policyCmd
}
