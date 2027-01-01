package runtime

import (
	"context"
	"os"
	"path/filepath"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credfile"
	"github.com/Work-Fort/Combine/internal/infra/credgit"
)

// CredentialHelperCommand is the argument with which git starts this program to get a
// forge token.
const CredentialHelperCommand = "git-credential-helper"

// credentialProviders are the forges that take the token of a person.
var credentialProviders = map[string]credentials.Provider{
	domain.ForgeProviderGitHub: {Origin: "https://github.com", User: "x-access-token"},
}

// credentialGit runs git with the token of a person.
func credentialGit(cfg *config.Config, logger *log.Logger) credgit.Git {
	exe := cfg.Executable
	if exe == "" {
		var err error
		if exe, err = os.Executable(); err != nil {
			logger.Warn("the path of combine is unknown, so git can't use forge credentials", "err", err)
			return credgit.Git{}
		}
	}
	return credgit.Git{
		Helper:  []string{exe, CredentialHelperCommand},
		RepoDir: func(name string) string { return filepath.Join(cfg.DataPath, "repos", name+".git") },
	}
}

// startCredentials starts the storage of forge credentials. It also returns what
// stops it. The storage may be used until then.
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
