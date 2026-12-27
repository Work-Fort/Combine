package backend

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
)

// fakeWebhooks replaces parts of a port.
type fakeWebhooks struct {
	domain.Webhooks
	send      func(context.Context, domain.WebhookMessage) error
	redeliver func(context.Context, domain.Webhook, domain.WebhookDelivery) (domain.Redelivery, error)
}

func (f *fakeWebhooks) Send(ctx context.Context, m domain.WebhookMessage) error {
	return f.send(ctx, m)
}

func (f *fakeWebhooks) Redeliver(ctx context.Context, w domain.Webhook, d domain.WebhookDelivery) (domain.Redelivery, error) {
	return f.redeliver(ctx, w, d)
}
