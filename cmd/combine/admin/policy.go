package admin

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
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
			pol, err := policy.Parse(data)
			if err != nil {
				return err
			}
			cfg := config.FromContext(ctx)
			store := domain.StoreFromContext(ctx)
			granted, err := pol.HasAdminGrant(ctx, store)
			if err != nil {
				return err
			}
			bootSuper, err := policy.AnySuperAdmin(ctx, store, cfg.BootstrapSuperAdmins)
			if err != nil {
				return err
			}
			if len(cfg.BootstrapAdmins) == 0 && !bootSuper && !granted {
				return fmt.Errorf("refusing a policy that grants policy:admin to nobody without a bootstrap admin")
			}
			var file func() (*policy.Policy, error)
			if cfg.PolicyFile != "" {
				file = func() (*policy.Policy, error) { return policy.LoadFile(cfg.PolicyFile) }
			}
			active, err := policy.Resolve(ctx, store, file, policy.Bootstrap{Admins: cfg.BootstrapAdmins, SuperAdmins: cfg.BootstrapSuperAdmins, HiveTeams: cfg.Hive.URL != "", RepoDir: filepath.Join(cfg.DataPath, "repos"), Leads: cmd.ProjectLeads(cfg, store)})
			if err != nil {
				return err
			}
			old := active.Policy
			if old == nil {
				old = &policy.Policy{}
			}
			// Nobody is signed in here, so the caller cannot be a super admin.
			if err := policy.CheckSuperAdmins(ctx, store, old, pol, policy.Caller{}); err != nil {
				auditErr := store.CreateSuperAdminAudit(ctx, &domain.SuperAdminAudit{
					ID: uuid.NewString(), ActorID: offlineActor, ActorName: offlineActor, AuthMethod: "offline",
					Action: "combine admin policy import", Result: domain.SuperAdminAuditRefused, Detail: err.Error(),
					PolicyRevision: active.Revision, CreatedAt: time.Now(),
				})
				return errors.Join(fmt.Errorf("%w; keep it unchanged here and edit it online as a super admin (see --bootstrap-super-admin)", err), auditErr)
			}
			if err := policy.CheckWildcards(old, pol); err != nil {
				return err
			}
			if err := policy.CheckTeams(active.Teams, old, pol); err != nil {
				return err
			}
			if err := policy.CheckBundles(active.Bundles, old, pol); err != nil {
				return err
			}
			if err := active.Attach(pol).CheckAssertions(); err != nil {
				return err
			}
			bootstrap := policy.Bootstrap{Admins: cfg.BootstrapAdmins, SuperAdmins: cfg.BootstrapSuperAdmins}
			super, _, err := pol.WithBootstrap(bootstrap).SuperAdminWarnings(ctx, store)
			if err != nil {
				return err
			}
			rev, err := policy.Save(ctx, store, pol, active.Revision, offlineActor, note)
			if err != nil {
				return err
			}
			for _, w := range append(active.Attach(pol).Warnings(), super...) {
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
