package backend

import (
	"context"
	"sync"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/network"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/app/storageusage"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/background"
)

// BackendConfig holds the configuration for the backend.
type BackendConfig struct {
	AdminKeys []domain.AuthorizedKey
	// GitRefFormat is the default for new and imported repositories, used only
	// if Settings is nil.
	GitRefFormat string
	// Settings holds the settings that can change at runtime.
	Settings *settings.Service
	// Access holds the access settings given at startup.
	Access               domain.AccessSettings
	UpstreamAllowedHosts []string
	UpstreamAllowPrivate bool
	UpstreamCACert       string
	// LocalMode allows the network settings in the database.
	LocalMode bool
	// ServiceURLs are Combine's own and those of the services it uses, which
	// the network settings never send through a proxy.
	ServiceURLs []string
	// ForgeAdapters are the forges Combine can talk to, by provider, e.g.
	// domain.ForgeProviderGitHub. Repositories of any other are refused.
	ForgeAdapters map[string]domain.ForgeAdapter
	// Forge replaces the forge of every provider, e.g. with a fake in tests.
	Forge domain.Forge
	// Ports are the adapters for Git, files and other servers.
	Ports domain.Ports
	// ProjectLeads asks Hive who the Leads of projects are, for the merge ceiling.
	// Nil means that there is no Hive, so nobody is a Lead.
	ProjectLeads domain.ProjectLeadDirectory
}

// Backend is the Combine backend that handles users, repositories, and
// server settings management and operations.
type Backend struct {
	// ctx ends background work.
	ctx       context.Context
	store     domain.Store
	cfg       BackendConfig
	logger    *log.Logger
	cache     *cache
	network   *network.Service
	bundles   *bundles.Service
	usage     *storageusage.Service
	syncMu    sync.Mutex
	repoLocks map[string]*sync.Mutex

	forgeState forgeState
	// grants is the access that people gave. Set it before the server runs.
	grants *grants.Service
	// ciStates caches commit CI summaries for the pull request index.
	ciStates forgeCIStates
	// running are the background reads of CI states.
	running background.Group

	// githubWebURL replaces https://github.com in the clone URLs of
	// repositories created on GitHub, in tests.
	githubWebURL string

	// bulkRedeliveries holds the IDs of the webhooks with a running
	// RedeliverFailedWebhookDeliveries.
	bulkRedeliveries sync.Map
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
		ctx:    ctx,
		store:  store,
		cfg:    cfg,
		logger: logger,
		network: network.New(store, network.Config{
			Managed:     cfg.LocalMode,
			CACertFile:  cfg.UpstreamCACert,
			System:      cfg.Ports.Network,
			ServiceURLs: cfg.ServiceURLs,
		}, logger),
		bundles:   bundles.New(store, cfg.Settings, cfg.Ports.Bundles, logger.WithPrefix("bundles")),
		repoLocks: make(map[string]*sync.Mutex),
	}

	b.usage = storageusage.New(ctx, store, cfg.Ports.Repos, b.bundles.KeepUnpromoted, logger.WithPrefix("storage-usage"))

	// TODO: implement a proper caching interface
	cache := newCache(b, 1000)
	b.cache = cache

	return b
}

// Wait waits for what runs in the background, except for tasks. The context of New
// must have ended.
func (d *Backend) Wait() {
	d.running.Wait()
	d.usage.Wait()
}

// Store returns the backend's store.
func (d *Backend) Store() domain.Store {
	return d.store
}

// Settings returns the settings that can change at runtime.
func (d *Backend) Settings() *settings.Service {
	return d.cfg.Settings
}

// Network returns the settings for connections to upstreams.
func (d *Backend) Network() *network.Service {
	return d.network
}

// Bundles returns the store of private web bundles.
func (d *Backend) Bundles() *bundles.Service {
	return d.bundles
}

// gitRefFormat returns the ref storage for a new repository.
func (d *Backend) gitRefFormat(ctx context.Context) (string, error) {
	return d.cfg.Settings.Usable(ctx, domain.SettingGitRefFormat)
}

// Config returns the backend's config.
func (d *Backend) Config() BackendConfig {
	return d.cfg
}

// StorageUsage returns the service that counts what Combine stores.
func (d *Backend) StorageUsage() *storageusage.Service {
	return d.usage
}
