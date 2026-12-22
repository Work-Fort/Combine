package admin

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

func newLFSCmd() *cobra.Command {
	lfsCmd := &cobra.Command{
		Use:   "lfs",
		Short: "Maintain stored Git LFS objects",
	}
	lfsCmd.AddCommand(newLFSVerifyCmd())
	return lfsCmd
}

func newLFSVerifyCmd() *cobra.Command {
	var (
		repoName string
		repair   bool
	)
	verifyCmd := &cobra.Command{
		Use:   "verify",
		Short: "Check the content of every stored Git LFS object",
		Long: `Read every stored Git LFS object and compare it with its object ID and recorded size.

Without --repair, this only reports. With it, bad files move to the directory
"corrupt" next to the repository's objects and their rows are deleted, so that the
next push uploads them again. Rows without a file are deleted too. If only the
recorded size is wrong, it is corrected and the file stays.

The command fails if a problem is left.`,
		Args:               cobra.NoArgs,
		PersistentPreRunE:  cmd.ChainedInitBackendContext,
		PersistentPostRunE: cmd.CloseStoreContext,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			be := backend.FromContext(ctx)
			var names []string
			if repoName != "" {
				names = []string{utils.SanitizeRepo(repoName)}
			} else {
				repos, err := be.Repositories(ctx)
				if err != nil {
					return fmt.Errorf("list repositories: %w", err)
				}
				for _, r := range repos {
					names = append(names, r.Name)
				}
			}

			var checked, problems, repaired, failed int
			for _, name := range names {
				n, err := be.VerifyLFSObjects(ctx, name, repair, func(p backend.LFSProblem) {
					problems++
					line := fmt.Sprintf("%s: %s: %s", name, p.Name, p.Problem)
					switch {
					case p.Repaired:
						repaired++
						line += "; " + p.Repair
					case p.Repair != "":
						line += "; not repaired: " + p.Repair
					}
					fmt.Fprintln(c.OutOrStdout(), line)
				})
				checked += n
				if err != nil {
					fmt.Fprintf(c.ErrOrStderr(), "%s: verify failed: %v\n", name, err)
					failed++
				}
			}
			fmt.Fprintf(c.OutOrStdout(), "Checked %d objects in %d repositories: %d problems, %d repaired\n", checked, len(names), problems, repaired)

			if failed > 0 {
				return fmt.Errorf("could not check %d repositories", failed)
			}
			if left := problems - repaired; left > 0 {
				return fmt.Errorf("%d LFS objects have problems", left)
			}
			return nil
		},
	}
	verifyCmd.Flags().StringVar(&repoName, "repo", "", "Check only this repository")
	verifyCmd.Flags().BoolVar(&repair, "repair", false, "Move bad files aside and delete their rows")
	return verifyCmd
}
