package testports

import (
	"context"
	"path/filepath"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// webhooks is the real adapter with the store of each call, and the settings that
// tests put into its context or else cfg.
type webhooks struct{ cfg *config.Config }

// Webhooks returns the port with the settings in cfg.
func Webhooks(cfg *config.Config) domain.Webhooks { return webhooks{cfg} }

func (w webhooks) of(ctx context.Context) webhook.Webhooks {
	h := webhook.Webhooks{Store: domain.StoreFromContext(ctx)}
	cfg := config.FromContext(ctx)
	if cfg == nil {
		cfg = w.cfg
	}
	if cfg != nil {
		h.Repos = git.NewRepositories(filepath.Join(cfg.DataPath, "repos"))
		h.Settings = webhook.Settings{
			HTTPURL: cfg.HTTP.PublicURL, SSHURL: cfg.SSH.PublicURL,
			InternalHosts: cfg.Webhook.InternalHosts,
			CertFile:      cfg.Hive.Cert, KeyFile: cfg.Hive.Key, CACertFile: cfg.Hive.CACert,
		}
	}
	return h
}

func (w webhooks) CheckURL(ctx context.Context, url string) error {
	return w.of(ctx).CheckURL(ctx, url)
}

func (w webhooks) Prepare(ctx context.Context, repo *domain.Repo, by *domain.Identity, e domain.RepoEvent) (domain.WebhookMessage, error) {
	return w.of(ctx).Prepare(ctx, repo, by, e)
}

func (w webhooks) Send(ctx context.Context, m domain.WebhookMessage) error {
	return w.of(ctx).Send(ctx, m)
}

func (w webhooks) Redeliver(ctx context.Context, h domain.Webhook, d domain.WebhookDelivery) (domain.Redelivery, error) {
	return w.of(ctx).Redeliver(ctx, h, d)
}
