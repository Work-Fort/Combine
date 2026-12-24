package storetest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Webhooks tests the format of the webhooks of s, which must not hold a
// repository named webhook-format. It returns the ID of that repository.
func Webhooks(t *testing.T, s domain.Store) int64 {
	t.Helper()
	ctx := t.Context()
	repo := &domain.Repo{Name: "webhook-format"}
	if err := s.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	created, err := s.GetRepoByName(ctx, repo.Name)
	if err != nil {
		t.Fatal(err)
	}
	repoID := created.ID

	const event = 1
	check := func(id int64, url, format string, active bool) {
		t.Helper()
		byID, err := s.GetWebhookByID(ctx, repoID, id)
		if err != nil {
			t.Fatal(err)
		}
		got := []*domain.Webhook{byID}
		all, err := s.ListWebhooksByRepoID(ctx, repoID)
		if err != nil {
			t.Fatal(err)
		}
		byEvent, err := s.ListWebhooksByRepoIDWhereEvent(ctx, repoID, []int{event})
		if err != nil {
			t.Fatal(err)
		}
		for i, list := range [][]*domain.Webhook{all, byEvent} {
			found := false
			for _, w := range list {
				if w.ID == id {
					got, found = append(got, w), true
				}
			}
			// Only active webhooks are listed by event.
			if want := i == 0 || active; found != want {
				t.Errorf("webhook %d (active %v) in list %d = %v, want %v", id, active, i, found, want)
			}
		}
		for _, w := range got {
			if w.URL != url || w.Format != format || w.Active != active || w.ContentType != 0 {
				t.Errorf("webhook = %+v, want url %s, format %s, active %v", w, url, format, active)
			}
		}
	}

	for _, format := range []string{domain.WebhookFormatLegacy, domain.WebhookFormatStandard} {
		url := "https://example.com/" + format
		id, err := s.CreateWebhook(ctx, repoID, url, 0, format, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CreateWebhookEvents(ctx, id, []int{event}); err != nil {
			t.Fatal(err)
		}
		check(id, url, format, true)

		other := domain.WebhookFormatStandard
		if format == other {
			other = domain.WebhookFormatLegacy
		}
		if err := s.UpdateWebhookByID(ctx, repoID, id, url+"/new", 0, other, false); err != nil {
			t.Fatal(err)
		}
		check(id, url+"/new", other, false)
		if err := s.UpdateWebhookByID(ctx, repoID, id, url, 0, format, true); err != nil {
			t.Fatal(err)
		}
		check(id, url, format, true)
	}
	redeliveries(t, s, repoID)
	return repoID
}

// redeliveries tests which deliveries count as failed and as sent again.
func redeliveries(t *testing.T, s domain.Store, repoID int64) {
	t.Helper()
	ctx := t.Context()
	newHook := func(name string) int64 {
		t.Helper()
		id, err := s.CreateWebhook(ctx, repoID, "https://example.com/"+name, 0, domain.WebhookFormatLegacy, true)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	hook, other := newHook("redeliver"), newHook("other")
	add := func(hook int64, status int, reqErr error, from *uuid.UUID) uuid.UUID {
		t.Helper()
		id := uuid.New()
		if err := s.CreateWebhookDelivery(ctx, id, hook, 1, "https://example.com", "POST", reqErr, "h", "b", status, "", "", from); err != nil {
			t.Fatal(err)
		}
		return id
	}
	refused := errors.New("refused")
	start := time.Now().Add(-time.Minute)
	first := add(hook, 0, refused, nil)
	add(hook, 200, nil, nil)
	add(hook, 204, nil, nil)
	redirect := add(hook, 302, nil, nil)
	broken := add(hook, 500, nil, nil)
	cut := add(hook, 200, refused, nil)
	add(other, 500, nil, nil)
	again := add(hook, 500, nil, &first)
	add(hook, 200, nil, &broken)

	got, err := s.ListFailedWebhookDeliveries(ctx, hook, start)
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.FailedWebhookDelivery{
		{ID: first, Redelivered: true}, {ID: redirect}, {ID: broken, Redelivered: true}, {ID: cut}, {ID: again},
	}
	if !slices.Equal(got, want) {
		t.Errorf("failed deliveries = %v, want %v", got, want)
	}

	d, err := s.GetWebhookDeliveryByID(ctx, hook, again)
	if err != nil {
		t.Fatal(err)
	}
	if d.RedeliveredFrom == nil || *d.RedeliveredFrom != first {
		t.Errorf("redelivered from %v, want %s", d.RedeliveredFrom, first)
	}
	// The time a delivery was recorded is still included, in any time zone.
	east := time.FixedZone("east", 5*3600)
	if got, err = s.ListFailedWebhookDeliveries(ctx, hook, d.CreatedAt.In(east)); err != nil || !slices.Contains(got, domain.FailedWebhookDelivery{ID: again}) {
		t.Errorf("since its own time = %v (%v), want %s in it", got, err, again)
	}
	if got, err = s.ListFailedWebhookDeliveries(ctx, hook, time.Now().Add(time.Hour)); err != nil || len(got) != 0 {
		t.Errorf("since later = %v (%v), want none", got, err)
	}

	all, err := s.ListWebhookDeliveriesByWebhookID(ctx, hook)
	if err != nil || len(all) != 8 {
		t.Fatalf("deliveries = %d (%v), want 8", len(all), err)
	}
	if i := slices.IndexFunc(all, func(d *domain.WebhookDelivery) bool { return d.ID == first }); i < 0 || all[i].RedeliveredFrom != nil {
		t.Errorf("first delivery is missing or marked as a redelivery")
	}
}
