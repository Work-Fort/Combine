package webhook

import (
	"context"
	"slices"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.WebhookRules = Webhooks{}

// CheckWebhook implements domain.WebhookRules.
func (w Webhooks) CheckWebhook(ctx context.Context, h *domain.Webhook, contentType string, events []string) ([]int, error) {
	var ids []int
	for _, name := range events {
		ev, err := domain.ParseWebhookEvent(name)
		if err != nil {
			return nil, &domain.InvalidWebhookError{Reason: "webhook.events has an unknown event."}
		}
		ids = append(ids, int(ev))
	}
	slices.Sort(ids)
	ct := domain.WebhookContentTypeJSON
	if contentType == "form" {
		ct = domain.WebhookContentTypeForm
	}
	h.ContentType = int(ct)
	if err := domain.ValidateWebhookFormat(h.Format, ct); err != nil {
		return nil, &domain.InvalidWebhookError{Reason: "webhook.format can't be used like this."}
	}
	if err := w.CheckURL(ctx, h.URL); err != nil {
		return nil, &domain.InvalidWebhookError{Reason: "Combine can't send webhooks to this URL."}
	}
	return slices.Compact(ids), nil
}
