package webhook

import (
	"context"
	"path/filepath"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// fromContext returns webhooks with the settings and the store in ctx.
func fromContext(ctx context.Context) Webhooks {
	h := Webhooks{Store: domain.StoreFromContext(ctx)}
	if cfg := config.FromContext(ctx); cfg != nil {
		h.Repos = git.NewRepositories(filepath.Join(cfg.DataPath, "repos"))
		h.Settings = Settings{
			HTTPURL: cfg.HTTP.PublicURL, SSHURL: cfg.SSH.PublicURL,
			InternalHosts: cfg.Webhook.InternalHosts,
			CertFile:      cfg.Hive.Cert, KeyFile: cfg.Hive.Key, CACertFile: cfg.Hive.CACert,
		}
	}
	return h
}
