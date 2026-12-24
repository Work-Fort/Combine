package web

import (
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// The answers of api_webhooks.go and api_webhook_redeliver.go before they had
// Proto types.

type webhookResponse struct {
	ID          int64     `json:"id"`
	URL         string    `json:"url"`
	Events      []string  `json:"events"`
	ContentType string    `json:"content_type"`
	Format      string    `json:"format"`
	Active      bool      `json:"active"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func webhookToResponse(w *domain.Webhook, events []*domain.WebhookEvent) webhookResponse {
	evStrs := make([]string, 0, len(events))
	for _, e := range events {
		evStrs = append(evStrs, webhook.Event(e.Event).String())
	}
	return webhookResponse{
		ID:          w.ID,
		URL:         w.URL,
		Events:      evStrs,
		ContentType: contentTypeToString(w.ContentType),
		Format:      w.Format,
		Active:      w.Active,
		CreatedAt:   w.CreatedAt,
		UpdatedAt:   w.UpdatedAt,
	}
}

type redeliveryResponse struct {
	DeliveryID      uuid.UUID `json:"delivery_id"`
	RedeliveredFrom uuid.UUID `json:"redelivered_from"`
	Success         bool      `json:"success"`
	ResponseStatus  int       `json:"response_status"`
	Error           string    `json:"error,omitempty"`
}

type bulkRedeliveryResponse struct {
	Sent      int `json:"sent"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
	Remaining int `json:"remaining"`
}

func TestWebhookAnswersStayPlain(t *testing.T) {
	for _, events := range [][]*domain.WebhookEvent{nil, {{Event: int(webhook.EventPush)}}} {
		samePlainFor(t, func(w *domain.Webhook) webhookResponse { return webhookToResponse(w, events) },
			func(w *domain.Webhook) *combinev1.RepoWebhook { return webhookToProto(w, events) }, &domain.Webhook{})
	}
	id, from := uuid.New(), uuid.New()
	samePlain(t, redeliveryResponse{DeliveryID: id, RedeliveredFrom: from},
		&combinev1.RedeliverWebhookResponse{DeliveryId: id.String(), RedeliveredFrom: from.String()})
	samePlain(t, redeliveryResponse{DeliveryID: id, RedeliveredFrom: from, Success: true, ResponseStatus: 500, Error: "e"},
		&combinev1.RedeliverWebhookResponse{DeliveryId: id.String(), RedeliveredFrom: from.String(), Success: true, ResponseStatus: 500, Error: "e"})
	samePlainFor(t, func(b backend.BulkRedelivery) bulkRedeliveryResponse { return bulkRedeliveryResponse(b) }, bulkRedeliveryToProto, backend.BulkRedelivery{})
	stopped := bulkRedeliveryToProto(backend.BulkRedelivery{Sent: 1})
	stopped.Error = "e"
	samePlain(t, map[string]any{"error": "e", "sent": 1, "skipped": 0, "failed": 0, "remaining": 0}, stopped)
}

// A missing list of events stays as it is, an empty one empties it.
func TestUpdateWebhookEvents(t *testing.T) {
	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{}, log.New(&strings.Builder{}))
	a := &browseAPI{t: t, router: router}
	a.expect(201, "root", "POST", "/repos", `{"name":"app"}`, "")
	a.expect(201, "root", "POST", "/repos/app/webhooks", `{"url":"https://93.184.216.34/hook","events":["push"]}`, `"id":1`)
	const path = "/repos/app/webhooks/1"
	a.expect(200, "root", "PATCH", path, `{"active":false}`, `"events":["push"]`)
	a.expect(200, "root", "PATCH", path, `{"events":null}`, `"events":["push"]`)
	a.expect(200, "root", "PATCH", path, `{"events":["issue_opened"]}`, `"events":["issue_opened"]`)
	a.expect(400, "root", "PATCH", path, `{"events":[7]}`, "invalid request body")
	a.expect(200, "root", "PATCH", path, `{"events":[]}`, `"events":[]`)
	a.expect(200, "root", "GET", path, "", `"active":false`)
}
