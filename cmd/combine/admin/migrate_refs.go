package admin

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

func newMigrateRefsCmd() *cobra.Command {
	var (
		repoName    string
		allRepos    bool
		targetFmt   string
		applyConfig bool
	)

	migrateCmd := &cobra.Command{
		Use:                "migrate-refs",
		Short:              "Migrate repository Git ref storage format (reftable or files)",
		Args:               cobra.NoArgs,
		PersistentPreRunE:  cmd.ChainedInitBackendContext,
		PersistentPostRunE: cmd.CloseStoreContext,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			repoName = strings.TrimSpace(repoName)
			if (repoName == "" && !allRepos) || (repoName != "" && allRepos) {
				return fmt.Errorf("specify exactly one of --repo or --all")
			}
			if err := domain.ValidateRefFormat(targetFmt); err != nil {
				return err
			}

			be := backend.FromContext(ctx)
			var names []string
			if allRepos {
				repos, err := be.Repositories(ctx)
				if err != nil {
					return fmt.Errorf("list repositories: %w", err)
				}
				names = make([]string, 0, len(repos))
				for _, r := range repos {
					names = append(names, r.Name)
				}
			} else {
				names = []string{utils.SanitizeRepo(repoName)}
			}

			var failed int
			for _, name := range names {
				repo, err := be.OpenRepo(name)
				if err != nil {
					fmt.Fprintf(c.ErrOrStderr(), "%s: error opening repo: %v\n", name, err)
					failed++
					continue
				}

				changed, err := gitpkg.MigrateRefs(ctx, repo.Path, targetFmt)
				if err != nil {
					fmt.Fprintf(c.ErrOrStderr(), "%s: migrate failed: %v\n", name, err)
					failed++
					continue
				}
				if applyConfig {
					if err := gitpkg.ApplyThroughputConfig(ctx, repo.Path); err != nil {
						fmt.Fprintf(c.ErrOrStderr(), "%s: apply config failed: %v\n", name, err)
						failed++
						continue
					}
				}
				if changed {
					fmt.Fprintf(c.OutOrStdout(), "%s: migrated to %s\n", name, targetFmt)
				} else {
					fmt.Fprintf(c.OutOrStdout(), "%s: already %s\n", name, targetFmt)
				}
			}

			if failed > 0 {
				return fmt.Errorf("%d repository migration(s) failed", failed)
			}
			return nil
		},
	}

	migrateCmd.Flags().StringVar(&repoName, "repo", "", "Single repository name to migrate")
	migrateCmd.Flags().BoolVar(&allRepos, "all", false, "Migrate all repositories")
	migrateCmd.Flags().StringVar(&targetFmt, "format", domain.RefFormatReftable, "Target Git ref format (reftable or files)")
	migrateCmd.Flags().BoolVar(&applyConfig, "apply-config", true, "Apply high-throughput local Git config to migrated repositories")

	return migrateCmd
}
