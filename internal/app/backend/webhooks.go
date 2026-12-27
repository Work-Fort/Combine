package backend

import (
	"context"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// CheckWebhookURL refuses an address that a webhook must not have. CreateWebhook
// and UpdateWebhook check it too.
func (b *Backend) CheckWebhookURL(ctx context.Context, url string) error {
	return b.cfg.Ports.Webhooks.CheckURL(ctx, url)
}

// CreateWebhook creates a webhook for a repository.
func (b *Backend) CreateWebhook(ctx context.Context, repo *domain.Repo, url string, contentType domain.WebhookContentType, format string, events []domain.WebhookEventType, active bool) error {
	// Validate webhook URL to prevent SSRF attacks
	if err := b.cfg.Ports.Webhooks.CheckURL(ctx, url); err != nil {
		return err //nolint:wrapcheck
	}
	if err := domain.ValidateWebhookFormat(format, contentType); err != nil {
		return err //nolint:wrapcheck
	}

	return b.store.Transaction(ctx, func(tx domain.Store) error {
		lastID, err := tx.CreateWebhook(ctx, repo.ID, url, int(contentType), format, active)
		if err != nil {
			return err
		}

		evs := make([]int, len(events))
		for i, e := range events {
			evs[i] = int(e)
		}
		return tx.CreateWebhookEvents(ctx, lastID, evs)
	})
}

// Webhook returns a webhook for a repository.
func (b *Backend) Webhook(ctx context.Context, repo *domain.Repo, id int64) (domain.Hook, error) {
	var wh domain.Hook
	if err := b.store.Transaction(ctx, func(tx domain.Store) error {
		h, err := tx.GetWebhookByID(ctx, repo.ID, id)
		if err != nil {
			return err
		}
		events, err := tx.ListWebhookEventsByWebhookID(ctx, id)
		if err != nil {
			return err
		}

		wh = domain.Hook{
			Webhook:     *h,
			ContentType: domain.WebhookContentType(h.ContentType), //nolint:gosec
			Events:      make([]domain.WebhookEventType, len(events)),
		}
		for i, e := range events {
			wh.Events[i] = domain.WebhookEventType(e.Event)
		}

		return nil
	}); err != nil {
		return domain.Hook{}, err
	}

	return wh, nil
}

// ListWebhooks lists webhooks for a repository.
func (b *Backend) ListWebhooks(ctx context.Context, repo *domain.Repo) ([]domain.Hook, error) {
	var webhooks []*domain.Webhook
	webhookEvents := map[int64][]*domain.WebhookEvent{}
	if err := b.store.Transaction(ctx, func(tx domain.Store) error {
		var err error
		webhooks, err = tx.ListWebhooksByRepoID(ctx, repo.ID)
		if err != nil {
			return err
		}

		for _, h := range webhooks {
			events, err := tx.ListWebhookEventsByWebhookID(ctx, h.ID)
			if err != nil {
				return err
			}
			webhookEvents[h.ID] = events
		}

		return nil
	}); err != nil {
		return nil, err
	}

	hooks := make([]domain.Hook, len(webhooks))
	for i, h := range webhooks {
		events := make([]domain.WebhookEventType, len(webhookEvents[h.ID]))
		for j, e := range webhookEvents[h.ID] {
			events[j] = domain.WebhookEventType(e.Event)
		}

		hooks[i] = domain.Hook{
			Webhook:     *h,
			ContentType: domain.WebhookContentType(h.ContentType), //nolint:gosec
			Events:      events,
		}
	}

	return hooks, nil
}

// UpdateWebhook updates a webhook.
func (b *Backend) UpdateWebhook(ctx context.Context, repo *domain.Repo, id int64, url string, contentType domain.WebhookContentType, format string, updatedEvents []domain.WebhookEventType, active bool) error {
	// Validate webhook URL to prevent SSRF attacks
	if err := b.cfg.Ports.Webhooks.CheckURL(ctx, url); err != nil {
		return err
	}
	if err := domain.ValidateWebhookFormat(format, contentType); err != nil {
		return err
	}

	return b.store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.UpdateWebhookByID(ctx, repo.ID, id, url, int(contentType), format, active); err != nil {
			return err
		}

		currentEvents, err := tx.ListWebhookEventsByWebhookID(ctx, id)
		if err != nil {
			return err
		}

		// Delete events that are no longer in the list.
		toBeDeleted := make([]int64, 0)
		for _, e := range currentEvents {
			found := false
			for _, ne := range updatedEvents {
				if int(ne) == e.Event {
					found = true
					break
				}
			}
			if !found {
				toBeDeleted = append(toBeDeleted, e.ID)
			}
		}

		if err := tx.DeleteWebhookEventsByID(ctx, toBeDeleted); err != nil {
			return err
		}

		// Prune events that are already in the list.
		newEvents := make([]int, 0)
		for _, e := range updatedEvents {
			found := false
			for _, ne := range currentEvents {
				if int(e) == ne.Event {
					found = true
					break
				}
			}
			if !found {
				newEvents = append(newEvents, int(e))
			}
		}

		return tx.CreateWebhookEvents(ctx, id, newEvents)
	})
}

// DeleteWebhook deletes a webhook for a repository.
func (b *Backend) DeleteWebhook(ctx context.Context, repo *domain.Repo, id int64) error {
	return b.store.Transaction(ctx, func(tx domain.Store) error {
		_, err := tx.GetWebhookByID(ctx, repo.ID, id)
		if err != nil {
			return err
		}
		return tx.DeleteWebhookForRepoByID(ctx, repo.ID, id)
	})
}

// ListWebhookDeliveries lists webhook deliveries for a webhook.
func (b *Backend) ListWebhookDeliveries(ctx context.Context, id int64) ([]domain.Delivery, error) {
	deliveries, err := b.store.ListWebhookDeliveriesByWebhookID(ctx, id)
	if err != nil {
		return nil, err
	}

	ds := make([]domain.Delivery, len(deliveries))
	for i, d := range deliveries {
		ds[i] = domain.Delivery{
			WebhookDelivery: *d,
			Event:           domain.WebhookEventType(d.Event),
		}
	}

	return ds, nil
}

// WebhookDelivery returns a webhook delivery.
func (b *Backend) WebhookDelivery(ctx context.Context, webhookID int64, id uuid.UUID) (domain.Delivery, error) {
	d, err := b.store.GetWebhookDeliveryByID(ctx, webhookID, id)
	if err != nil {
		return domain.Delivery{}, err
	}

	return domain.Delivery{
		WebhookDelivery: *d,
		Event:           domain.WebhookEventType(d.Event),
	}, nil
}
