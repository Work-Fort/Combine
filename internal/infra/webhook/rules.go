package webhook

import (
	"context"
	"slices"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Rules implements domain.WebhookRules.
type Rules struct{}

var _ domain.WebhookRules = Rules{}

// CheckWebhook implements domain.WebhookRules.
func (Rules) CheckWebhook(ctx context.Context, h *domain.Webhook, contentType string, events []string) ([]int, error) {
	var ids []int
	for _, name := range events {
		ev, err := ParseEvent(name)
		if err != nil {
			return nil, &domain.InvalidWebhookError{Reason: "webhook.events has an unknown event."}
		}
		ids = append(ids, int(ev))
	}
	slices.Sort(ids)
	ct := ContentTypeJSON
	if contentType == "form" {
		ct = ContentTypeForm
	}
	h.ContentType = int(ct)
	if err := ValidateFormat(h.Format, ct); err != nil {
		return nil, &domain.InvalidWebhookError{Reason: "webhook.format can't be used like this."}
	}
	if err := ValidateWebhookURL(ctx, h.URL); err != nil {
		return nil, &domain.InvalidWebhookError{Reason: "Combine can't send webhooks to this URL."}
	}
	return slices.Compact(ids), nil
}
