package admin

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credfile"
)

func newCredentialsCmd() *cobra.Command {
	credentialsCmd := &cobra.Command{
		Use:                "credentials",
		Short:              "Manage the key and the recovery of stored forge tokens",
		PersistentPreRunE:  cmd.ChainedInitBackendContext,
		PersistentPostRunE: cmd.CloseStoreContext,
	}

	status := &cobra.Command{
		Use:   "status",
		Short: "Show the keys, what still needs them, and the running servers",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			st, err := credentials.ReadStatus(c.Context(), domain.StoreFromContext(c.Context()))
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			fmt.Fprintf(out, "generation: %d\nactive key: %d\n", st.Generation, st.ActiveKey)
			for _, v := range slices.Sorted(maps.Keys(st.Tokens)) {
				fmt.Fprintf(out, "key %d: %d stored values\n", v, st.Tokens[v])
			}
			for _, r := range st.Replicas {
				fmt.Fprintf(out, "server %s: keys %v, seen %s\n", r.ID, r.KeyVersions, r.Seen.Format(time.RFC3339))
			}
			for _, v := range st.Removable {
				fmt.Fprintf(out, "key %d is not needed any more and can be removed from the key file\n", v)
			}
			return nil
		},
	}

	switchKey := &cobra.Command{
		Use:   "switch-key <version>",
		Short: "Make another key of the key file the active one",
		Long:  "Make another key the active one. Every running server must have it in its key file. They then encrypt the stored tokens again in the background.",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			v, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || v < 1 {
				return errors.New("the version must be a number from 1")
			}
			if err := credentials.SwitchKey(c.Context(), domain.StoreFromContext(c.Context()), v); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "key %d is active\n", v)
			return nil
		},
	}

	var version int64
	newKey := &cobra.Command{
		Use:   "new-key-file <file>",
		Short: "Write a new key file with one random key",
		Long:  "Write a new key file with one random key. It never replaces a file. Keep a copy of it, apart from the backup of the database.",
		Args:  cobra.ExactArgs(1),
		// It needs no configuration and no database.
		PersistentPreRunE:  func(*cobra.Command, []string) error { return nil },
		PersistentPostRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(_ *cobra.Command, args []string) error {
			if err := credentials.CreateKeyFile(credfile.Files{KeyFile: args[0]}, version); err != nil {
				return fmt.Errorf("make the key file %s: %w", args[0], err)
			}
			return nil
		},
	}
	newKey.Flags().Int64Var(&version, "key-version", 1, "Version of the key. Use a new one for each key")

	var yes bool
	recoverCmd := &cobra.Command{
		Use:   "recover",
		Short: "End all stored forge tokens and make the freshness mark match",
		Long: "End every stored forge token and grant, cancel their queued work, and make the freshness mark and the database match. " +
			"Run it as the last step of every restore, also if Combine reports no problem, after losing the key, and once to set the feature up. " +
			"Combine must be stopped. People then connect again.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg := config.FromContext(c.Context())
			if cfg.CredentialsMarkFile == "" {
				return errors.New("no mark file is configured (credentials.mark_file)")
			}
			if !yes {
				return errors.New("this ends every stored forge token: repeat it with --yes")
			}
			if err := credentials.Recover(c.Context(), domain.StoreFromContext(c.Context()), credfile.Files{MarkFile: cfg.CredentialsMarkFile}); err != nil {
				return fmt.Errorf("not complete, run it again (mark file %s): %w", cfg.CredentialsMarkFile, err)
			}
			fmt.Fprintln(c.OutOrStdout(), "all stored forge tokens are ended, and the freshness mark matches")
			return nil
		},
	}
	recoverCmd.Flags().BoolVar(&yes, "yes", false, "End every stored forge token")

	credentialsCmd.AddCommand(status, switchKey, newKey, recoverCmd)
	return credentialsCmd
}
