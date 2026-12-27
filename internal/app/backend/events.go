package backend

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
)

// SendEvent tells the webhooks of repo about an event that by caused. by may be
// nil, except for a review.
func (d *Backend) SendEvent(ctx context.Context, repo *domain.Repo, by *domain.Identity, e domain.RepoEvent) error {
	m, err := d.cfg.Ports.Webhooks.Prepare(ctx, repo, by, e)
	if err != nil {
		return err
	}
	return d.cfg.Ports.Webhooks.Send(ctx, m)
}
