package cmd

import (
	"context"
	"path/filepath"

	"github.com/charmbracelet/keygen"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/bundlefiles"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/jwk"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	"github.com/Work-Fort/Combine/internal/infra/storage"
	"github.com/Work-Fort/Combine/internal/infra/task"
	"github.com/Work-Fort/Combine/internal/infra/tokenfile"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// corePorts creates the adapters that the core works with.
func corePorts(ctx context.Context, cfg *config.Config, store domain.Store) domain.Ports {
	reposDir := filepath.Join(cfg.DataPath, "repos")
	repos := git.NewRepositories(reposDir)
	return domain.Ports{
		Repos: repos,
		Remote: &git.Remote{
			Repos:             repos,
			Dir:               cfg.DataPath,
			SSHKeyPath:        cfg.SSH.ClientKeyPath,
			SSHKnownHostsPath: filepath.Join(cfg.DataPath, "ssh", "known_hosts"),
		},
		Hooks:     hooks.Hooks{DataPath: cfg.DataPath},
		Server:    git.Server{Repos: repos, LogDir: filepath.Join(cfg.DataPath, "log"), Env: cfg.Environ},
		LFSTokens: jwk.LFSTokens{Key: func() (*keygen.SSHKeyPair, error) { return config.KeyPair(cfg) }, Issuer: cfg.HTTP.PublicURL},
		Bundles:   bundlefiles.Dir(filepath.Join(cfg.DataPath, "bundles")),
		LFSRemote: lfs.Remote{HTTPClient: outbound.HTTPClient},
		Network:   outbound.System{CADir: filepath.Join(cfg.DataPath, "upstream-ca")},
		Resolver:  outbound.Resolver{},
		Tokens:    tokenfile.Reader{},
		LFS:       storage.LFS{Dir: filepath.Join(cfg.DataPath, "lfs")},
		Webhooks:  webhooks(cfg, store),
		Tasks:     task.NewManager(ctx),
	}
}

// webhooks connects the core to what makes, checks and sends webhook messages.
func webhooks(cfg *config.Config, store domain.Store) webhook.Webhooks {
	return webhook.Webhooks{Store: store, Repos: git.NewRepositories(filepath.Join(cfg.DataPath, "repos")), Settings: webhook.Settings{
		HTTPURL:       cfg.HTTP.PublicURL,
		SSHURL:        cfg.SSH.PublicURL,
		InternalHosts: cfg.Webhook.InternalHosts,
		CertFile:      cfg.Hive.Cert,
		KeyFile:       cfg.Hive.Key,
		CACertFile:    cfg.Hive.CACert,
	}}
}
