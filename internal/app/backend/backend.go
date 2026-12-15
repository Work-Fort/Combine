package backend

import (
	"context"
	"sync"

	"charm.land/log/v2"
	"golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/task"
)

// BackendConfig holds the configuration for the backend.
type BackendConfig struct {
	RepoDir           string
	DataDir           string
	AdminKeys         []ssh.PublicKey
	SSHClientKeyPath  string
	SSHKnownHostsPath string
	// GitRefFormat is the default for new and imported repositories, used only
	// if Settings is nil.
	GitRefFormat string
	// Settings holds the settings that can change at runtime.
	Settings *settings.Service
	// Access holds the access settings given at startup.
	Access            domain.AccessSettings
	UpstreamTokenFile string
	// UpstreamOrgTokens maps a lowercased upstream owner/org to its token file;
	// owners without an entry use UpstreamTokenFile.
	UpstreamOrgTokens    map[string]string
	UpstreamAllowedHosts []string
	UpstreamAllowPrivate bool
	UpstreamCACert       string
	// UpstreamGitHubAPIURL overrides https://api.github.com, e.g. in tests.
	UpstreamGitHubAPIURL string
}

// Backend is the Combine backend that handles users, repositories, and
// server settings management and operations.
type Backend struct {
	store     domain.Store
	cfg       BackendConfig
	logger    *log.Logger
	cache     *cache
	manager   *task.Manager
	syncMu    sync.Mutex
	repoLocks map[string]*sync.Mutex
}

// New returns a new Combine backend.
func New(ctx context.Context, store domain.Store, cfg BackendConfig, logger *log.Logger) *Backend {
	if logger == nil {
		logger = log.FromContext(ctx).WithPrefix("backend")
	}
	if cfg.Settings == nil {
		static := make(map[string]domain.StaticSetting)
		if cfg.GitRefFormat != "" {
			static[domain.SettingGitRefFormat] = domain.StaticSetting{Value: cfg.GitRefFormat, Source: domain.SettingFromConfigFile}
		}
		cfg.Settings = settings.New(store, static, logger)
	}
	if cfg.UpstreamAllowedHosts == nil {
		cfg.UpstreamAllowedHosts = []string{"github.com"}
	}
	b := &Backend{
		store:     store,
		cfg:       cfg,
		logger:    logger,
		manager:   task.NewManager(ctx),
		repoLocks: make(map[string]*sync.Mutex),
	}

	// TODO: implement a proper caching interface
	cache := newCache(b, 1000)
	b.cache = cache

	return b
}

// Store returns the backend's store.
func (d *Backend) Store() domain.Store {
	return d.store
}

// Settings returns the settings that can change at runtime.
func (d *Backend) Settings() *settings.Service {
	return d.cfg.Settings
}

// gitRefFormat returns the ref storage for a new repository.
func (d *Backend) gitRefFormat(ctx context.Context) (string, error) {
	return d.cfg.Settings.Usable(ctx, domain.SettingGitRefFormat)
}

// Config returns the backend's config.
func (d *Backend) Config() BackendConfig {
	return d.cfg
}
