package cmd

import (
	"path/filepath"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/bundlefiles"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/storage"
	"github.com/Work-Fort/Combine/internal/infra/tokenfile"
)

// corePorts creates the adapters that the core works with.
func corePorts(cfg *config.Config) domain.Ports {
	repos := git.NewRepositories(filepath.Join(cfg.DataPath, "repos"))
	return domain.Ports{
		Repos: repos,
		Remote: &git.Remote{
			Repos:             repos,
			Dir:               cfg.DataPath,
			SSHKeyPath:        cfg.SSH.ClientKeyPath,
			SSHKnownHostsPath: filepath.Join(cfg.DataPath, "ssh", "known_hosts"),
		},
		Hooks:   hooks.Hooks{DataPath: cfg.DataPath},
		Bundles: bundlefiles.Dir(filepath.Join(cfg.DataPath, "bundles")),
		Tokens:  tokenfile.Reader{},
		LFS:     storage.LFS{Dir: filepath.Join(cfg.DataPath, "lfs")},
	}
}
