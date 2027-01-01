package cmd

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credfile"
	"github.com/Work-Fort/Combine/internal/infra/credgit"
	"github.com/Work-Fort/Combine/internal/runtime"
)

// NewCredentialHelperCmd creates the command that git runs to get a token. It
// needs no configuration and must not print anything else.
func NewCredentialHelperCmd() *cobra.Command {
	return &cobra.Command{
		Use:               runtime.CredentialHelperCommand,
		Short:             "Give git a forge token (run by git, started by Combine)",
		Hidden:            true,
		Args:              cobra.ExactArgs(2),
		SilenceUsage:      true,
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(c *cobra.Command, args []string) error {
			return credgit.RunHelper(args, c.InOrStdin(), c.OutOrStdout())
		},
	}
}

// CredentialKeyFile returns the port to a key file.
func CredentialKeyFile(path string) domain.CredentialKeyFile { return credfile.Files{KeyFile: path} }

// CredentialMarkFile returns the path in the settings of ctx, which may be empty,
// and the port to the mark there.
func CredentialMarkFile(ctx context.Context) (string, domain.CredentialFiles) {
	path := config.FromContext(ctx).CredentialsMarkFile
	return path, credfile.Files{MarkFile: path}
}
