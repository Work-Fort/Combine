// Package testports connects the real adapters for tests of the core and of what
// calls it, as cmd does for the server.
package testports

import (
	"context"
	"path/filepath"
	"sync"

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
)

// New returns ports that keep everything below dataDir.
func New(dataDir string) domain.Ports { return Fill(domain.Ports{}, dataDir) }

// WithRepos is New with the repositories in another directory.
func WithRepos(dataDir, repoDir string) domain.Ports { return Fill(Repos(repoDir), dataDir) }

// Repos returns only the port for the repositories in dir, for Fill.
func Repos(dir string) domain.Ports { return domain.Ports{Repos: git.NewRepositories(dir)} }

// Fill adds the ports that p doesn't have.
func Fill(p domain.Ports, dataDir string) domain.Ports {
	if p.Repos == nil {
		p.Repos = git.NewRepositories(filepath.Join(dataDir, "repos"))
	}
	if p.Remote == nil {
		p.Remote = &git.Remote{Repos: p.Repos.(*git.Repositories), Dir: dataDir}
	}
	if p.Hooks == nil {
		p.Hooks = hooks.Hooks{DataPath: dataDir}
	}
	cfg := config.DefaultConfig()
	cfg.DataPath = dataDir
	if p.Server == nil {
		repos, ok := p.Repos.(*git.Repositories)
		if !ok {
			repos = git.NewRepositories(filepath.Join(dataDir, "repos"))
		}
		p.Server = git.Server{Repos: repos, LogDir: filepath.Join(dataDir, "log"), Env: cfg.Environ}
	}
	if p.LFSTokens == nil {
		// One key for all tokens, also if there is no file for it.
		p.LFSTokens = jwk.LFSTokens{Issuer: "http://localhost", Key: sync.OnceValues(func() (*keygen.SSHKeyPair, error) {
			return keygen.New(filepath.Join(dataDir, "host_key"), keygen.WithKeyType(keygen.Ed25519))
		})}
	}
	if p.LFS == nil {
		p.LFS = storage.LFS{Dir: filepath.Join(dataDir, "lfs")}
	}
	if p.Bundles == nil {
		p.Bundles = bundlefiles.Dir(filepath.Join(dataDir, "bundles"))
	}
	if p.LFSRemote == nil {
		p.LFSRemote = lfs.Remote{HTTPClient: outbound.HTTPClient}
	}
	if p.Network == nil {
		p.Network = outbound.System{CADir: filepath.Join(dataDir, "upstream-ca")}
	}
	if p.Resolver == nil {
		p.Resolver = outbound.Resolver{}
	}
	if p.Tokens == nil {
		p.Tokens = tokenfile.Reader{}
	}
	if p.Webhooks == nil {
		p.Webhooks = Webhooks(cfg)
	}
	if p.Policies == nil {
		p.Policies = policies{}
	}
	if p.Tasks == nil {
		p.Tasks = task.NewManager(context.Background())
	}
	return p
}
