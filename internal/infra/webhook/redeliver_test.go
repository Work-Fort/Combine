package webhook

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// A form body is sent unchanged with its content type, also after the webhook
// switched to JSON.
func TestRedeliver_Form(t *testing.T) {
	url, got := newReceiver(t)
	ctx, s, w := newHook(t, url, domain.WebhookFormatLegacy)
	w.ContentType = int(domain.WebhookContentTypeForm)
	if err := fromContext(ctx).SendWebhook(ctx, *w, domain.WebhookEventPush, pushFor(w, "a <b> & c")); err != nil {
		t.Fatal(err)
	}
	ds, err := s.ListWebhookDeliveriesByWebhookID(ctx, w.ID)
	if err != nil || len(ds) != 1 {
		t.Fatalf("deliveries = %v, %v", ds, err)
	}
	w.ContentType = int(domain.WebhookContentTypeJSON)
	res, err := fromContext(ctx).Redeliver(ctx, *w, *ds[0])
	if err != nil || !res.Succeeded() {
		t.Fatalf("redelivery = %+v, %v", res, err)
	}
	first, again := (*got)[0], (*got)[1]
	if again.body != first.body || again.header.Get("Content-Type") != first.header.Get("Content-Type") {
		t.Errorf("redelivered %v %s, want %v %s", again.header, again.body, first.header, first.body)
	}
	if again.header.Get("X-SoftServe-Event") != "push" {
		t.Errorf("headers = %v", again.header)
	}
	stored, err := s.GetWebhookDeliveryByID(ctx, w.ID, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.RedeliveredFrom == nil || *stored.RedeliveredFrom != ds[0].ID || stored.RequestBody != ds[0].RequestBody {
		t.Errorf("stored redelivery = %+v", stored)
	}
}

// A redelivery follows the address rules of any delivery, and a refused one is
// recorded.
func TestRedeliver_AddressRules(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	ctx, s, w := newHook(t, srv.URL, domain.WebhookFormatLegacy)
	d := domain.WebhookDelivery{ID: uuid.NewString(), Event: int(domain.WebhookEventPush), RequestBody: "{}"}
	res, err := fromContext(ctx).Redeliver(ctx, *w, d)
	if err != nil {
		t.Fatal(err)
	}
	if res.Succeeded() || !errors.Is(res.RequestError, ErrPrivateIP) || hits != 0 {
		t.Errorf("redelivery = %+v with %d requests, want ErrPrivateIP", res, hits)
	}

	ca := newTestCA(t)
	w.URL = "http://" + internalHost + "/hook"
	if res, err = fromContext(domain.WithStoreContext(internalContext(t, ca), s)).Redeliver(domain.WithStoreContext(internalContext(t, ca), s), *w, d); err != nil || !errors.Is(res.RequestError, ErrInternalScheme) {
		t.Errorf("http to an internal host = %+v, %v, want ErrInternalScheme", res, err)
	}
	if ds, err := s.ListWebhookDeliveriesByWebhookID(ctx, w.ID); err != nil || len(ds) != 2 {
		t.Errorf("recorded %d deliveries (%v), want 2", len(ds), err)
	}
}

// An answer cut short is recorded as a failure.
func TestSendWebhook_AnswerCutShort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = w.Write([]byte("abc"))
	}))
	defer srv.Close()
	old := secureHTTPClient
	secureHTTPClient = srv.Client()
	defer func() { secureHTTPClient = old }()
	ctx, s, w := newHook(t, srv.URL, domain.WebhookFormatLegacy)
	if err := fromContext(ctx).SendWebhook(ctx, *w, domain.WebhookEventPush, pushFor(w, "x")); err != nil {
		t.Fatal(err)
	}
	ds, err := s.ListWebhookDeliveriesByWebhookID(ctx, w.ID)
	if err != nil || len(ds) != 1 || !strings.Contains(ds[0].RequestError, "read the answer") || ds[0].ResponseBody != "abc" {
		t.Errorf("deliveries = %+v, %v", ds, err)
	}
}
