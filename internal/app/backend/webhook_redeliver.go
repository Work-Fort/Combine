package backend

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

const (
	// maxBulkRedeliveries bounds the deliveries that one bulk call sends.
	maxBulkRedeliveries = 500
	// bulkRedeliveryTime is how long one bulk call starts new deliveries. A
	// receiver that hangs takes 30 seconds each.
	bulkRedeliveryTime = 2 * time.Minute
)

// ErrRedeliveryRunning refuses a second bulk redelivery of a webhook, which
// would send the same deliveries.
var ErrRedeliveryRunning = errors.New("failed deliveries of this webhook are already being sent again")

// ErrWebhookInactive refuses to send deliveries to an inactive webhook.
var ErrWebhookInactive = errors.New("this webhook is inactive; activate it to send deliveries again")

// RedeliveryActor is who asks for a redelivery, for the audit log.
type RedeliveryActor struct {
	ID   string
	Name string
}

// BulkRedelivery counts what RedeliverFailedWebhookDeliveries did.
type BulkRedelivery struct {
	Sent      int // accepted by the receiver
	Skipped   int // already sent again before this call
	Failed    int // sent again, and failed again
	Remaining int // left for another call
}

// RedeliverWebhookDelivery sends a stored delivery of a webhook again, as a
// new delivery.
func (d *Backend) RedeliverWebhookDelivery(ctx context.Context, repo *domain.Repo, id int64, delID uuid.UUID, actor RedeliveryActor) (webhook.Redelivery, error) {
	wh, err := d.store.GetWebhookByID(ctx, repo.ID, id)
	if err != nil {
		return webhook.Redelivery{}, err
	}
	if !wh.Active {
		return webhook.Redelivery{}, ErrWebhookInactive
	}
	return d.redeliverOne(ctx, repo, wh, delID, actor)
}

func (d *Backend) redeliverOne(ctx context.Context, repo *domain.Repo, wh *domain.Webhook, delID uuid.UUID, actor RedeliveryActor) (webhook.Redelivery, error) {
	delivery, err := d.store.GetWebhookDeliveryByID(ctx, wh.ID, delID)
	if err != nil {
		return webhook.Redelivery{}, err
	}
	redeliver := d.redeliver
	if redeliver == nil {
		redeliver = webhook.Redeliver
	}
	// A client that hangs up must not keep a sent delivery from being
	// recorded. The delivery has its own timeout.
	res, err := redeliver(context.WithoutCancel(ctx), *wh, *delivery)

	logger := d.logger.With("audit", "webhook_redeliver", "actor", actor.Name, "actor_id", actor.ID,
		"repo", repo.Name, "webhook_id", wh.ID, "delivery_id", delID, "new_delivery_id", res.ID, "response_status", res.ResponseStatus)
	switch {
	case err != nil:
		logger.Error("failed to record a webhook redelivery", "err", err)
	case !res.Succeeded():
		logger.Warn("webhook redelivery failed", "err", res.RequestError)
	default:
		logger.Info("sent a webhook delivery again")
	}
	return res, err
}

// RedeliverFailedWebhookDeliveries sends the failed deliveries of a webhook
// since a time again, oldest first, except those that already were.
func (d *Backend) RedeliverFailedWebhookDeliveries(ctx context.Context, repo *domain.Repo, id int64, since time.Time, actor RedeliveryActor) (res BulkRedelivery, err error) {
	wh, err := d.store.GetWebhookByID(ctx, repo.ID, id)
	if err != nil {
		return res, err
	}
	if !wh.Active {
		return res, ErrWebhookInactive
	}
	if _, running := d.bulkRedeliveries.LoadOrStore(wh.ID, true); running {
		return res, ErrRedeliveryRunning
	}
	defer d.bulkRedeliveries.Delete(wh.ID)

	failed, err := d.store.ListFailedWebhookDeliveries(ctx, wh.ID, since)
	if err != nil {
		return res, err
	}
	var todo []uuid.UUID
	for _, f := range failed {
		if f.Redelivered {
			res.Skipped++
		} else {
			todo = append(todo, f.ID)
		}
	}
	res.Remaining = len(todo)

	defer func() {
		logger := d.logger.With("audit", "webhook_redeliver_failed", "actor", actor.Name, "actor_id", actor.ID,
			"repo", repo.Name, "webhook_id", wh.ID, "since", since.UTC().Format(time.RFC3339),
			"sent", res.Sent, "failed", res.Failed, "skipped", res.Skipped, "remaining", res.Remaining)
		if err != nil {
			logger.Error("stopped sending failed webhook deliveries again", "err", err)
			return
		}
		logger.Info("sent failed webhook deliveries again")
	}()

	deadline := time.Now().Add(bulkRedeliveryTime)
	for _, delID := range todo[:min(len(todo), maxBulkRedeliveries)] {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if time.Now().After(deadline) {
			break
		}
		one, err := d.redeliverOne(ctx, repo, wh, delID, actor)
		if err != nil {
			return res, err
		}
		res.Remaining--
		if one.Succeeded() {
			res.Sent++
		} else {
			res.Failed++
		}
	}
	return res, nil
}
