package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"charm.land/log/v2"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/hive"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/upstreamhttp"
)

// ChainedInitBackendContext chains the root command's PersistentPreRunE
// (which loads config) with backend initialization. Use this as
// PersistentPreRunE on subcommands that override the root's hook.
func ChainedInitBackendContext(c *cobra.Command, args []string) error {
	// Walk up to root and invoke its PersistentPreRunE to load config.
	root := c.Root()
	if root != nil && root.PersistentPreRunE != nil {
		if err := root.PersistentPreRunE(c, args); err != nil {
			return err
		}
	}
	return InitBackendContext(c, args)
}

// InitBackendContext initializes the backend context.
func InitBackendContext(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx)
	if _, err := os.Stat(cfg.DataPath); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(cfg.DataPath, os.ModePerm); err != nil {
			return fmt.Errorf("create data directory: %w", err)
		}
	}

	store, err := infra.Open(cfg.DB.DataSource)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}

	ctx = domain.WithStoreContext(ctx, store)

	beCfg := backend.BackendConfig{
		RepoDir:              filepath.Join(cfg.DataPath, "repos"),
		DataDir:              cfg.DataPath,
		AdminKeys:            cfg.AdminKeys(),
		SSHClientKeyPath:     cfg.SSH.ClientKeyPath,
		SSHKnownHostsPath:    filepath.Join(cfg.DataPath, "ssh", "known_hosts"),
		Settings:             settings.New(store, cfg.StaticSettings, logger.WithPrefix("settings")).WithUpstreamTokenDir(cfg.Upstream.TokenDir),
		Access:               cfg.Access,
		UpstreamAllowedHosts: cfg.Upstream.AllowedHosts,
		UpstreamAllowPrivate: cfg.Upstream.AllowPrivate,
		UpstreamCACert:       cfg.Upstream.CACert,
		UpstreamHTTP:         upstreamhttp.Connector{},
		LocalMode:            cfg.LocalMode,
		ServiceURLs:          cfg.ServiceURLs(),
		ForgeAdapters:        forgeAdapters(""),
		ProjectLeads:         ProjectLeads(cfg, store),
	}
	be := backend.New(ctx, store, beCfg, logger.WithPrefix("backend"))
	ctx = backend.WithContext(ctx, be)
	ctx = provisioning.WithPushes(ctx, newPushes(cfg, store, storedPolicy(cfg, store)))

	cmd.SetContext(ctx)

	return nil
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

// CloseStoreContext closes the store context.
func CloseStoreContext(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	store := domain.StoreFromContext(ctx)
	if store != nil {
		if err := store.Close(); err != nil {
			return fmt.Errorf("close store: %w", err)
		}
	}

	return nil
}

// InitializeHooks initializes the hooks.
func InitializeHooks(ctx context.Context, cfg *config.Config, be *backend.Backend) error {
	repos, err := be.Repositories(ctx)
	if err != nil {
		return err
	}

	for _, repo := range repos {
		if err := hooks.GenerateHooks(ctx, cfg, repo.Name); err != nil {
			return err
		}
	}

	return nil
}
