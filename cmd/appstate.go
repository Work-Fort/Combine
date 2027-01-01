package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"

	"charm.land/log/v2"
	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/app/appstate"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/database"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/folder"
	"github.com/Work-Fort/Combine/internal/config"
)

// NewAppStateCmd creates the commands that work on app state without a server.
func NewAppStateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app-state",
		Short: "Export, import and clean up app state on the server's host",
		Long: "Work on the app state of this host, with the same configuration as the server. " +
			"No server may use it meanwhile: stop Combine, or run it without --app-state-enabled.",
	}

	var skipDamaged bool
	export := &cobra.Command{
		Use:   "export <file>",
		Short: "Write the app state of all users to a new file",
		Long: "Write the app state of all users, with its tables and files, to a new tar file. " +
			"It has private data of the users in plain form.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) (err error) {
			f, err := os.OpenFile(args[0], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			defer func() {
				if err = errors.Join(err, f.Close()); err != nil {
					err = errors.Join(err, os.Remove(args[0]))
				}
			}()
			total, err := offlineAppState(c).Export(c.Context(), f, skipDamaged)
			if err != nil {
				return err
			}
			if n := len(total.Damaged); n > 0 {
				c.PrintErrf("warning: %d files were missing or damaged and are not in the export\n", n)
			}
			fmt.Fprintf(c.OutOrStdout(), "exported %d rows and %d files (%s)\n", total.Rows, total.Files, humanize.IBytes(uint64(total.Bytes)))
			return f.Sync()
		},
	}
	export.Flags().BoolVar(&skipDamaged, "skip-damaged", false, "Export the rest if stored files are missing or damaged, instead of failing")

	load := &cobra.Command{
		Use:   "import <file>",
		Short: "Add an export to a server without app state",
		Long: "Add an export to a server that has no app state yet. If it fails, nothing is imported. " +
			"Use the same version of Combine as for the export.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			f, err := os.Open(args[0])
			if err != nil {
				return err
			}
			defer f.Close()
			total, err := offlineAppState(c).Import(c.Context(), f)
			if err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "imported %d rows and %d files (%s)\n", total.Rows, total.Files, humanize.IBytes(uint64(total.Bytes)))
			return nil
		},
	}

	var remove bool
	cleanup := &cobra.Command{
		Use:   "cleanup",
		Short: "Find stored files that the database does not know",
		Long: "Find stored files that the database does not know, as after restoring the folder from an older backup. " +
			"Without --delete it only counts them.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			n, size, err := offlineAppState(c).Cleanup(c.Context(), remove)
			if err != nil {
				return err
			}
			verb := "found"
			if remove {
				verb = "deleted"
			}
			fmt.Fprintf(c.OutOrStdout(), "%s %d files that the database does not know (%s)\n", verb, n, humanize.IBytes(uint64(size)))
			return nil
		},
	}
	cleanup.Flags().BoolVar(&remove, "delete", false, "Delete the files. Check first that the database is the right one")

	cmd.AddCommand(export, load, cleanup)
	return cmd
}

func offlineAppState(c *cobra.Command) appstate.Offline {
	cfg := config.FromContext(c.Context())
	logger := log.FromContext(c.Context())
	return appstate.Offline{
		OpenStore: func(ctx context.Context) (appstate.Store, error) {
			store, err := database.Open(ctx, cfg.DB.DataSource)
			if err != nil {
				return nil, err
			}
			return store, nil
		},
		Files:  folder.New(cfg.AppStateDir(), logger),
		Logger: logger,
	}
}
