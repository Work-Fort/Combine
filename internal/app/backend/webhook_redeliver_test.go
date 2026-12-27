package backend

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

type redeliverEnv struct {
	hooks *fakeWebhooks
	t     *testing.T
	be    *Backend
	log   *bytes.Buffer
	repo  *domain.Repo
	hook  int64
	// sent are the deliveries sent again; status is what the receiver answers.
	sent   []uuid.UUID
	status int
}

func newRedeliverEnv(t *testing.T) *redeliverEnv {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &redeliverEnv{t: t, log: &bytes.Buffer{}, status: 200}
	e.be = New(t.Context(), st, BackendConfig{Ports: testports.New(t.TempDir())}, log.New(e.log))
	if err := st.CreateRepo(t.Context(), &domain.Repo{Name: "hooked"}); err != nil {
		t.Fatal(err)
	}
	if e.repo, err = st.GetRepoByName(t.Context(), "hooked"); err != nil {
		t.Fatal(err)
	}
	if e.hook, err = st.CreateWebhook(t.Context(), e.repo.ID, "https://example.com", 0, domain.WebhookFormatLegacy, true); err != nil {
		t.Fatal(err)
	}
	e.hooks = &fakeWebhooks{Webhooks: e.be.cfg.Ports.Webhooks}
	e.be.cfg.Ports.Webhooks = e.hooks
	e.hooks.redeliver = func(ctx context.Context, _ domain.Webhook, d domain.WebhookDelivery) (domain.Redelivery, error) {
		e.sent = append(e.sent, d.ID)
		return domain.Redelivery{ID: e.add(e.status, &d.ID), ResponseStatus: e.status}, ctx.Err()
	}
	return e
}

func (e *redeliverEnv) add(status int, from *uuid.UUID) uuid.UUID {
	e.t.Helper()
	id := uuid.New()
	if err := e.be.store.CreateWebhookDelivery(e.t.Context(), id, e.hook, 1, "u", "POST", nil, "", "secret-body", status, "", "", from); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *redeliverEnv) bulk(want BulkRedelivery) {
	e.t.Helper()
	e.sent = nil
	got, err := e.be.RedeliverFailedWebhookDeliveries(e.t.Context(), e.repo, e.hook, time.Now().Add(-time.Hour), RedeliveryActor{ID: "u1", Name: "ops"})
	if err != nil || got != want {
		e.t.Fatalf("bulk = %+v, %v, want %+v", got, err, want)
	}
}

func TestRedeliverFailed(t *testing.T) {
	e := newRedeliverEnv(t)
	a := e.add(502, nil)
	e.add(200, nil)
	b := e.add(500, nil)

	// The receiver is still broken: each is sent once, oldest first.
	e.status = 503
	e.bulk(BulkRedelivery{Failed: 2})
	if !slices.Equal(e.sent, []uuid.UUID{a, b}) {
		t.Errorf("sent %v, want %v", e.sent, []uuid.UUID{a, b})
	}
	// Then only the failed redeliveries are left to send.
	e.status = 200
	e.bulk(BulkRedelivery{Sent: 2, Skipped: 2})
	if slices.Contains(e.sent, a) || slices.Contains(e.sent, b) {
		t.Errorf("sent an already redelivered delivery again: %v", e.sent)
	}
	e.bulk(BulkRedelivery{Skipped: 4})

	for _, want := range []string{"audit=webhook_redeliver ", "audit=webhook_redeliver_failed", "actor=ops", "repo=hooked", a.String()} {
		if !strings.Contains(e.log.String(), want) {
			t.Errorf("log has no %q:\n%s", want, e.log)
		}
	}
	if strings.Contains(e.log.String(), "secret-body") {
		t.Error("the payload is in the log")
	}
}

func TestRedeliverFailed_Cap(t *testing.T) {
	e := newRedeliverEnv(t)
	for range maxBulkRedeliveries + 3 {
		e.add(500, nil)
	}
	e.bulk(BulkRedelivery{Sent: maxBulkRedeliveries, Remaining: 3})
	e.bulk(BulkRedelivery{Sent: 3, Skipped: maxBulkRedeliveries})
}

func TestRedeliverFailed_OneAtATime(t *testing.T) {
	e := newRedeliverEnv(t)
	e.add(500, nil)
	inner := e.hooks.redeliver
	e.hooks.redeliver = func(ctx context.Context, w domain.Webhook, d domain.WebhookDelivery) (domain.Redelivery, error) {
		if _, err := e.be.RedeliverFailedWebhookDeliveries(ctx, e.repo, e.hook, time.Time{}, RedeliveryActor{}); !errors.Is(err, ErrRedeliveryRunning) {
			t.Errorf("second call = %v, want ErrRedeliveryRunning", err)
		}
		return inner(ctx, w, d)
	}
	e.bulk(BulkRedelivery{Sent: 1})
	e.bulk(BulkRedelivery{Skipped: 1}) // the first call ended
}

// When the client hangs up, the delivery being sent is still recorded and no
// other one starts.
func TestRedeliverFailed_ClientGone(t *testing.T) {
	e := newRedeliverEnv(t)
	e.add(500, nil)
	e.add(500, nil)
	ctx, cancel := context.WithCancel(t.Context())
	inner := e.hooks.redeliver
	e.hooks.redeliver = func(ctx context.Context, w domain.Webhook, d domain.WebhookDelivery) (domain.Redelivery, error) {
		cancel()
		return inner(ctx, w, d)
	}
	got, err := e.be.RedeliverFailedWebhookDeliveries(ctx, e.repo, e.hook, time.Time{}, RedeliveryActor{})
	if want := (BulkRedelivery{Sent: 1, Remaining: 1}); !errors.Is(err, context.Canceled) || got != want {
		t.Errorf("bulk = %+v, %v, want %+v and context.Canceled", got, err, want)
	}
}
