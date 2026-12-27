package cmd

import (
	"context"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/repofiles"
)

// repoFiles connects the directories of repositories to Git.
func repoFiles(cfg *config.Config) domain.RepoFiles {
	return repofiles.New(cfg.DataPath, repofiles.Git{
		Init: func(ctx context.Context, path, refFormat string) error {
			_, err := git.InitWithRefFormat(ctx, path, true, refFormat)
			return err
		},
		HasRefs: git.HasRefs, SetHead: git.SetHead, WriteHooks: hooks.GenerateHooksWithPaths,
	})
}

// newPushes returns what decides about first pushes, in the server and in the hooks
// that Git runs.
func newPushes(cfg *config.Config, store domain.Store, pol func(context.Context) (*policy.Policy, error)) *provisioning.Pushes {
	return provisioning.NewPushes(store, repoFiles(cfg), policy.StartRights{Policy: pol}, cfg.OIDC.TokenIssuer())
}

// storedPolicy reads the policy anew, for a process without a policy.Provider.
func storedPolicy(cfg *config.Config, store domain.Store) func(context.Context) (*policy.Policy, error) {
	return func(ctx context.Context) (*policy.Policy, error) {
		snap, err := resolvePolicy(ctx, cfg, store, nil)
		return snap.Policy, err
	}
}
