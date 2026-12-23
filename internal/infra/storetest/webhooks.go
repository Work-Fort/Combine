package storetest

import (
	"testing"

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
		for _, list := range [][]*domain.Webhook{all, byEvent} {
			found := false
			for _, w := range list {
				if w.ID == id {
					got, found = append(got, w), true
				}
			}
			if !found {
				t.Errorf("webhook %d is missing from a list", id)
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
	}
	return repoID
}
