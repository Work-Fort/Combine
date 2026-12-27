package cmd

import (
	"context"
	"path/filepath"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	infrapolicy "github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/publicgit"
	"github.com/Work-Fort/Combine/internal/infra/repofiles"
)

// repoFiles connects the directories of repositories to Git.
func repoFiles(cfg *config.Config) domain.ImportFiles {
	return repofiles.New(cfg.DataPath, repofiles.Git{
		Init: func(ctx context.Context, path, refFormat string) error {
			_, err := git.InitWithRefFormat(ctx, path, true, refFormat)
			return err
		},
		HasRefs: git.HasRefs, HasBranch: git.HasBranch, SetHead: git.SetHead, WriteHooks: hooks.GenerateHooksWithPaths,
	})
}

// imports connects what imports in the background need. It has no way to a token or
// key of this server, only to those that people gave in creds.
func imports(files domain.ImportFiles, be *backend.Backend, creds *credentials.Service) *provisioning.Imports {
	source := publicgit.Source{NewTransport: outbound.NewTransport}
	return &provisioning.Imports{
		Files: files, Source: source, Access: be.PublicSourceAccess(),
		Limits: be.Settings().ImportLimits, Forge: be.PublicForgeRepo,
		Private: &provisioning.PrivateSources{Credentials: creds, Forge: be.PersonalForge, Source: source},
	}
}

// newPushes returns what decides about first pushes, in the server and in the hooks
// that Git runs.
func newPushes(cfg *config.Config, store domain.Store, pol func(context.Context) (*infrapolicy.Policy, error)) *provisioning.Pushes {
	return provisioning.NewPushes(store, repoFiles(cfg), infrapolicy.StartRights{Policy: pol}, cfg.OIDC.TokenIssuer())
}

// storedPolicy reads the policy anew, for a process without a policy.Provider.
func storedPolicy(cfg *config.Config, store domain.Store) func(context.Context) (*infrapolicy.Policy, error) {
	return func(ctx context.Context) (*infrapolicy.Policy, error) {
		var file func() (*infrapolicy.Policy, error)
		if cfg.PolicyFile != "" {
			file = func() (*infrapolicy.Policy, error) { return infrapolicy.LoadFile(cfg.PolicyFile) }
		}
		snap, err := infrapolicy.Resolve(ctx, store, file, infrapolicy.Bootstrap{
			Admins: cfg.BootstrapAdmins, SuperAdmins: cfg.BootstrapSuperAdmins, HiveTeams: cfg.Hive.URL != "", RepoDir: filepath.Join(cfg.DataPath, "repos"),
		})
		return snap.Policy, err
	}
}
