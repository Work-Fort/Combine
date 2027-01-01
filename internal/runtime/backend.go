package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/hive"
	"github.com/Work-Fort/Combine/internal/infra/task"
	"github.com/Work-Fort/Combine/internal/infra/tokenfile"
)

func backendConfig(cfg *config.Config, store domain.Store, ports domain.Ports, githubAPIURL string, logger *log.Logger) backend.BackendConfig {
	return backend.BackendConfig{
		AdminKeys:            cfg.AdminKeys(),
		Settings:             settings.New(store, cfg.StaticSettings, logger.WithPrefix("settings")).WithUpstreamTokenDir(cfg.Upstream.TokenDir, tokenfile.Reader{}),
		Access:               cfg.Access,
		UpstreamAllowedHosts: cfg.Upstream.AllowedHosts,
		UpstreamAllowPrivate: cfg.Upstream.AllowPrivate,
		UpstreamCACert:       cfg.Upstream.CACert,
		LocalMode:            cfg.LocalMode,
		ServiceURLs:          cfg.ServiceURLs(),
		ForgeAdapters:        forgeAdapters(githubAPIURL),
		Ports:                ports,
	}
}

// WithBackend opens the store and adds it and the backend to ctx, for a process beside
// the server, such as a git hook. The caller closes the store in the returned context.
func WithBackend(ctx context.Context, cfg *config.Config, logger *log.Logger) (context.Context, error) {
	if _, err := os.Stat(cfg.DataPath); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(cfg.DataPath, os.ModePerm); err != nil {
			return ctx, fmt.Errorf("create data directory: %w", err)
		}
	}

	store, err := infra.Open(cfg.DB.DataSource)
	if err != nil {
		return ctx, fmt.Errorf("open store: %w", err)
	}
	ctx = domain.WithStoreContext(ctx, store)

	beCfg := backendConfig(cfg, store, corePorts(cfg, store, task.NewManager(ctx)), "", logger)
	beCfg.ProjectLeads = ProjectLeads(cfg, store)
	ctx = backend.WithContext(ctx, backend.New(ctx, store, beCfg, logger.WithPrefix("backend")))
	return provisioning.WithPushes(ctx, newPushes(cfg, store, storedPolicy(cfg, store))), nil
}

func hiveConfig(cfg *config.Config) hive.Config {
	return hive.Config{URL: cfg.Hive.URL, CertFile: cfg.Hive.Cert, KeyFile: cfg.Hive.Key, CACertFile: cfg.Hive.CACert}
}

// ProjectLeads returns what asks Hive who the Leads of projects are, or nil if no
// Hive is configured.
func ProjectLeads(cfg *config.Config, store domain.TeamDirectoryStore) domain.ProjectLeadDirectory {
	if cfg.Hive.URL == "" {
		return nil
	}
	return hive.NewLeads(hiveConfig(cfg), store)
}
