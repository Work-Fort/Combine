package cmd

import (
	"context"
	"os"
	"path/filepath"

	"charm.land/log/v2"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credfile"
	"github.com/Work-Fort/Combine/internal/infra/credgit"
)

const credentialHelperCommand = "git-credential-helper"

// credentialProviders are the forges that take the token of a person.
var credentialProviders = map[string]credentials.Provider{
	domain.ForgeProviderGitHub: {Origin: "https://github.com", User: "x-access-token"},
}

// credentialGit runs git with the token of a person.
func credentialGit(cfg *config.Config, logger *log.Logger) credgit.Git {
	exe, err := os.Executable()
	if err != nil {
		logger.Warn("the path of combine is unknown, so git can't use forge credentials", "err", err)
		return credgit.Git{}
	}
	return credgit.Git{
		Helper:  []string{exe, credentialHelperCommand},
		RepoDir: func(name string) string { return filepath.Join(cfg.DataPath, "repos", name+".git") },
	}
}

// startCredentials starts the storage of forge credentials. It also returns what
// stops it.
func startCredentials(ctx context.Context, cfg *config.Config, store domain.Store, checks *health.Registry, logger *log.Logger) (*credentials.Service, func()) {
	s := credentials.Start(ctx, credentials.Options{
		Store: store,
		Files: credfile.Files{KeyFile: cfg.CredentialsKeyFile, MarkFile: cfg.CredentialsMarkFile, DataPath: cfg.DataPath},
		Git:   credentialGit(cfg, logger),
		Local: cfg.LocalMode, Providers: credentialProviders, Logger: logger,
	})
	checks.Register("credentials", func(context.Context) domain.HealthResult {
		problem := s.Problem()
		switch {
		case problem == "":
			return domain.HealthResult{Severity: domain.HealthOK}
		case !s.Configured():
			return domain.HealthResult{Severity: domain.HealthOK, Message: problem}
		}
		return domain.HealthResult{Severity: domain.HealthWarning, Message: problem}
	})
	runCtx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		s.Run(runCtx)
	}()
	return s, func() {
		cancel()
		<-stopped
		if err := s.Close(); err != nil {
			logger.Warn("stopping the forge credentials failed", "err", err)
		}
	}
}

// NewCredentialHelperCmd creates the command that git runs to get a token. It
// needs no configuration and must not print anything else.
func NewCredentialHelperCmd() *cobra.Command {
	return &cobra.Command{
		Use:               credentialHelperCommand,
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
