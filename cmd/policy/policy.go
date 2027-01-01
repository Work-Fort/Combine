package policy

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	internalpolicy "github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/runtime"
)

// NewCmd creates the policy subcommand for validating and managing policy.
func NewCmd() *cobra.Command {
	policyCmd := &cobra.Command{
		Use:   "policy",
		Short: "Validate, inspect, and manage authorization policy",
	}

	checkCmd := &cobra.Command{
		Use:   "check <policy-file> [tests-file]",
		Short: "Validate a policy file, and run its tests and optionally those of a separate file",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			pol, err := runtime.LoadPolicyFile(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "policy OK: %s (%d groups, %d combine rules)\n", args[0], len(pol.Groups), len(pol.Combine))
			for _, w := range pol.WildcardWarnings() {
				fmt.Fprintln(c.ErrOrStderr(), "warning:", w)
			}
			for _, w := range pol.TeamRightsWarnings() {
				fmt.Fprintln(c.ErrOrStderr(), "warning:", w.Message)
			}

			if err := pol.CheckAssertions(); err != nil {
				if pol.NeedsHive() {
					fmt.Fprintln(c.ErrOrStderr(), "warning: teams and bundles from Hive are unknown here and grant nothing in this check")
				}
				return err
			}
			if n := len(pol.Tests); n > 0 {
				fmt.Fprintf(c.OutOrStdout(), "all %d tests in the policy passed\n", n)
			}

			if len(args) == 2 {
				data, err := os.ReadFile(args[1])
				if err != nil {
					return fmt.Errorf("read policy tests %s: %w", args[1], err)
				}
				results, err := internalpolicy.RunTests(pol, data)
				if err != nil {
					return err
				}
				failed := 0
				for _, r := range results {
					if r.Passed {
						fmt.Fprintf(c.OutOrStdout(), "PASS: %s\n", r.Name)
					} else {
						fmt.Fprintf(c.OutOrStdout(), "FAIL: %s (got %s, want %s)\n", r.Name, r.Got, r.Want)
						failed++
					}
				}
				if failed > 0 {
					return fmt.Errorf("%d of %d policy tests failed", failed, len(results))
				}
				fmt.Fprintf(c.OutOrStdout(), "all %d policy tests passed\n", len(results))
			}
			return nil
		},
	}

	policyCmd.AddCommand(checkCmd)
	policyCmd.AddCommand(remoteCommands()...)
	return policyCmd
}
