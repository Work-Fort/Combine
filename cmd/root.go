package cmd

import (
	"fmt"
	"os"
	"runtime/debug"

	"charm.land/log/v2"
	"github.com/spf13/cobra"
	"go.uber.org/automaxprocs/maxprocs"

	"github.com/Work-Fort/Combine/cmd/cli"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/infra/version"
)

var (
	// Version contains the application version number. It's set via ldflags.
	Version = ""

	// CommitSHA contains the SHA of the commit this was built against.
	CommitSHA = ""

	// CommitDate contains the date of the commit.
	CommitDate = ""

	rootCmd = &cobra.Command{
		Use:          "combine",
		Short:        "A self-hostable Git forge",
		Long:         "Combine is a self-hostable Git forge for the WorkFort platform.",
		SilenceUsage: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// 1. Ensure XDG dirs exist. Git hooks don't use them, and have no home to
			// make them in.
			if !isGitHook(cmd) {
				if err := config.InitDirs(); err != nil {
					return err
				}
			}

			// 2. Build the config
			cfg, err := loadConfig(cmd)
			if err != nil {
				return err
			}
			cmd.SetContext(config.WithContext(cmd.Context(), cfg))

			// 3. Create logger
			logger, f, err := newLogger(cfg)
			if err != nil {
				log.Errorf("failed to create logger: %v", err)
			} else {
				log.SetDefault(logger)
				cmd.SetContext(log.WithContext(cmd.Context(), logger))
				if f != nil {
					// The file will be closed when the process exits.
					// For long-lived daemons the file stays open.
					_ = f
				}
			}

			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
)

func isGitHook(cmd *cobra.Command) bool {
	p := cmd.Parent()
	return p != nil && p.Name() == "hook"
}

// loadConfig builds the config of a command from its flags, the environment and
// the config file. Git hooks use the daemon's instead.
func loadConfig(cmd *cobra.Command) (*config.Config, error) {
	if isGitHook(cmd) {
		cfg, err := config.FromDaemon()
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
		if cfg != nil {
			return cfg, nil
		}
	}
	if err := config.LoadConfig(); err != nil {
		return nil, err
	}
	config.BindDaemonFlags(cmd.Flags())
	cfg, err := config.FromViper()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return cfg, nil
}

func init() {
	config.InitViper()

	rootCmd.AddCommand(
		NewDaemonCmd(),
		NewServeCmd(), // alias for daemon, for backward compat with E2E tests
		NewAppStateCmd(),
		NewCredentialHelperCmd(),
		cli.NewSetupGrantsCmd(),
	)
	// admin, hook and the other API client commands are added in main.go

	rootCmd.CompletionOptions.HiddenDefaultCmd = true

	if len(CommitSHA) >= 7 {
		vt := rootCmd.VersionTemplate()
		rootCmd.SetVersionTemplate(vt[:len(vt)-1] + " (" + CommitSHA[0:7] + ")\n")
	}
	if Version == "" {
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Sum != "" {
			Version = info.Main.Version
		} else {
			Version = "unknown (built from source)"
		}
	}
	rootCmd.Version = Version

	version.Version = Version
	version.CommitSHA = CommitSHA
	version.CommitDate = CommitDate
}

// RootCmd returns the root cobra command for adding subcommands externally.
func RootCmd() *cobra.Command {
	return rootCmd
}

// Execute runs the root command.
func Execute() {
	// Set automaxprocs
	var opts []maxprocs.Option
	if config.IsVerbose() {
		opts = append(opts, maxprocs.Logger(log.Debugf))
	}
	if _, err := maxprocs.Set(opts...); err != nil {
		log.Warn("couldn't set automaxprocs", "error", err)
	}

	RefuseUnknownSubcommands(rootCmd)

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
