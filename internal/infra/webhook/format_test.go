package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

type received struct {
	header http.Header
	body   string
}

// newReceiver returns a webhook URL and the requests it gets. The delivery
// client refuses local addresses, so the test replaces it.
func newReceiver(t *testing.T) (string, *[]received) {
	t.Helper()
	var got []received
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, received{r.Header.Clone(), string(b)})
	}))
	t.Cleanup(srv.Close)
	old := secureHTTPClient
	secureHTTPClient = srv.Client()
	t.Cleanup(func() { secureHTTPClient = old })
	return srv.URL, &got
}

// newHook stores a webhook for push and branch or tag events.
func newHook(t *testing.T, url, format string) (context.Context, domain.Store, *domain.Webhook) {
	t.Helper()
	s, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := domain.WithStoreContext(t.Context(), s)
	if err := s.CreateRepo(ctx, &domain.Repo{Name: "combine"}); err != nil {
		t.Fatal(err)
	}
	repo, err := s.GetRepoByName(ctx, "combine")
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateWebhook(ctx, repo.ID, url, int(domain.WebhookContentTypeJSON), format, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateWebhookEvents(ctx, id, []int{int(domain.WebhookEventPush), int(domain.WebhookEventBranchTagCreate)}); err != nil {
		t.Fatal(err)
	}
	w, err := s.GetWebhookByID(ctx, repo.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, s, w
}

func pushFor(w *domain.Webhook, message string) PushEvent {
	e := PushEvent{Common: fxCommon(domain.WebhookEventPush), Ref: "refs/heads/master", Before: "a", After: "b"}
	e.Repository.ID = w.RepoID
	e.Commits = []Commit{{ID: "b", Message: message, Title: message}}
	return e
}

func bodyKeys(t *testing.T, body string) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return slices.Sorted(maps.Keys(m))
}

func TestSendEvent_Formats(t *testing.T) {
	for _, format := range []string{domain.WebhookFormatLegacy, domain.WebhookFormatStandard} {
		t.Run(format, func(t *testing.T) {
			url, got := newReceiver(t)
			ctx, s, w := newHook(t, url, format)
			payload := pushFor(w, "hello")
			before := time.Now().Unix()
			if err := fromContext(ctx).Send(ctx, payload); err != nil {
				t.Fatal(err)
			}
			if len(*got) != 1 {
				t.Fatalf("got %d requests, want 1", len(*got))
			}
			r := (*got)[0]
			delivery := r.header.Get("X-SoftServe-Delivery")
			if r.header.Get("X-SoftServe-Event") != "push" || delivery == "" ||
				r.header.Get("Content-Type") != "application/json" {
				t.Errorf("headers = %v", r.header)
			}

			if format == domain.WebhookFormatLegacy {
				want, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				if r.body != string(want)+"\n" {
					t.Errorf("body = %s, want %s", r.body, want)
				}
				if r.header.Get("webhook-id") != "" || r.header.Get("webhook-timestamp") != "" {
					t.Errorf("legacy delivery has Standard Webhooks headers: %v", r.header)
				}
			} else {
				if keys := bodyKeys(t, r.body); !slices.Equal(keys, []string{"data", "timestamp", "type"}) {
					t.Errorf("top-level fields = %v", keys)
				}
				var pushed combinev1.RepoPushed
				typ, at, err := wire.UnmarshalStandardWebhook([]byte(r.body), &pushed)
				if err != nil {
					t.Fatal(err)
				}
				if typ != "repo.pushed" || pushed.Commits[0].Message != "hello" {
					t.Errorf("type = %q, data = %v", typ, &pushed)
				}
				if r.header.Get("webhook-id") != delivery {
					t.Errorf("webhook-id = %q, want %q", r.header.Get("webhook-id"), delivery)
				}
				stamp, err := strconv.ParseInt(r.header.Get("webhook-timestamp"), 10, 64)
				if err != nil || stamp < before || stamp != at.Unix() {
					t.Errorf("webhook-timestamp = %d (%v), body timestamp %v", stamp, err, at)
				}
			}

			ds, err := s.ListWebhookDeliveriesByWebhookID(ctx, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(ds) != 1 || ds[0].RequestBody != r.body || ds[0].ID.String() != delivery || ds[0].ResponseStatus != 200 {
				t.Fatalf("stored deliveries = %+v", ds)
			}
			if format == domain.WebhookFormatStandard && !strings.Contains(ds[0].RequestHeaders, "Webhook-Id: "+delivery) &&
				!strings.Contains(ds[0].RequestHeaders, "webhook-id: "+delivery) {
				t.Errorf("stored headers = %s", ds[0].RequestHeaders)
			}

			// A redelivery sends the stored body in its own format, also
			// after the webhook switched to the other one.
			for _, now := range []string{domain.WebhookFormatLegacy, domain.WebhookFormatStandard} {
				w.Format = now
				res, err := fromContext(ctx).Redeliver(ctx, *w, *ds[0])
				if err != nil || !res.Succeeded() {
					t.Fatalf("redelivery = %+v, %v", res, err)
				}
				again := (*got)[len(*got)-1]
				if id := again.header.Get("X-SoftServe-Delivery"); id == delivery || id != res.ID.String() {
					t.Errorf("redelivery ID = %q, result %s, first %s", id, res.ID, delivery)
				}
				if again.body != r.body {
					t.Errorf("redelivered body = %s, want %s", again.body, r.body)
				}
				if (again.header.Get("webhook-id") != "") != (format == domain.WebhookFormatStandard) {
					t.Errorf("redelivery headers = %v", again.header)
				}
			}
		})
	}
}

func TestSendWebhook_StandardRefusesForm(t *testing.T) {
	url, got := newReceiver(t)
	ctx, _, w := newHook(t, url, domain.WebhookFormatStandard)
	w.ContentType = int(domain.WebhookContentTypeForm)
	if err := fromContext(ctx).SendWebhook(ctx, *w, domain.WebhookEventPush, pushFor(w, "x")); !errors.Is(err, domain.ErrInvalidWebhookFormat) {
		t.Errorf("err = %v, want domain.ErrInvalidWebhookFormat", err)
	}
	if len(*got) != 0 {
		t.Errorf("sent %d requests", len(*got))
	}
}

func TestValidateFormat(t *testing.T) {
	for _, tc := range []struct {
		format string
		ct     domain.WebhookContentType
		ok     bool
	}{
		{"legacy", domain.WebhookContentTypeJSON, true},
		{"legacy", domain.WebhookContentTypeForm, true},
		{"standard", domain.WebhookContentTypeJSON, true},
		{"standard", domain.WebhookContentTypeForm, false},
		{"", domain.WebhookContentTypeJSON, false},
		{"xml", domain.WebhookContentTypeJSON, false},
	} {
		if err := domain.ValidateWebhookFormat(tc.format, tc.ct); (err == nil) != tc.ok {
			t.Errorf("domain.ValidateWebhookFormat(%q, %v) = %v", tc.format, tc.ct, err)
		}
	}
}

// Text that isn't valid UTF-8 is still delivered, with the same replacement
// characters as the legacy JSON.
func TestSendEvent_InvalidUTF8(t *testing.T) {
	const latin1 = "caf\xe9 \xe9\xe8 ok é"
	url, got := newReceiver(t)
	ctx, _, w := newHook(t, url, domain.WebhookFormatStandard)

	legacyText := func(s string) string {
		t.Helper()
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var out string
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	send := func(p domain.WebhookMessage) []byte {
		t.Helper()
		if err := fromContext(ctx).Send(ctx, p); err != nil {
			t.Fatal(err)
		}
		return []byte((*got)[len(*got)-1].body)
	}

	push := pushFor(w, latin1)
	push.Commits[0].Author.Name = latin1
	push.Commits[0].Author.Date = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) // Proto can't encode it
	var pushed combinev1.RepoPushed
	if _, _, err := wire.UnmarshalStandardWebhook(send(push), &pushed); err != nil {
		t.Fatal(err)
	}
	c := pushed.Commits[0]
	if want := legacyText(latin1); c.Message != want || c.Title != want || c.Author.Name != want {
		t.Errorf("commit = %v, want text %q", c, want)
	}
	if c.Author.Date != nil {
		t.Errorf("author date = %v, want none", c.Author.Date)
	}

	for _, ref := range []string{"refs/heads/caf\xe9", "refs/tags/caf\xe9"} {
		e := BranchTagEvent{Common: fxCommon(domain.WebhookEventBranchTagCreate), Ref: ref, After: "b", Created: true}
		e.Repository.ID = w.RepoID
		var changed combinev1.RefChanged
		if _, _, err := wire.UnmarshalStandardWebhook(send(e), &changed); err != nil {
			t.Fatal(err)
		}
		if changed.Ref != legacyText(ref) {
			t.Errorf("ref = %q, want %q", changed.Ref, legacyText(ref))
		}
	}

	// Strings in lists.
	issue := IssueOpenedEvent{Common: fxCommon(domain.WebhookEventIssueOpened), Issue: IssuePayload{Labels: []string{"ok", latin1}}}
	raw, err := MarshalStandardWebhook(issue, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var ev combinev1.IssueEvent
	if _, _, err := wire.UnmarshalStandardWebhook(raw, &ev); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ok", legacyText(latin1)}; !slices.Equal(ev.Issue.Labels, want) {
		t.Errorf("labels = %q, want %q", ev.Issue.Labels, want)
	}
}

// Only active webhooks get an event; an inactive one gets them again once it
// is active.
func TestSendEvent_Inactive(t *testing.T) {
	url, got := newReceiver(t)
	ctx, s, active := newHook(t, url, domain.WebhookFormatLegacy)
	id, err := s.CreateWebhook(ctx, active.RepoID, url+"/paused", int(domain.WebhookContentTypeJSON), domain.WebhookFormatLegacy, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateWebhookEvents(ctx, id, []int{int(domain.WebhookEventPush)}); err != nil {
		t.Fatal(err)
	}
	// send returns how many deliveries each webhook has after another event.
	send := func() [2]int {
		t.Helper()
		if err := fromContext(ctx).Send(ctx, pushFor(active, "x")); err != nil {
			t.Fatal(err)
		}
		var n [2]int
		for i, hook := range []int64{active.ID, id} {
			ds, err := s.ListWebhookDeliveriesByWebhookID(ctx, hook)
			if err != nil {
				t.Fatal(err)
			}
			n[i] = len(ds)
		}
		return n
	}
	if n := send(); n != [2]int{1, 0} || len(*got) != 1 {
		t.Errorf("deliveries = %v with %d requests, want only the active webhook's", n, len(*got))
	}
	if err := s.UpdateWebhookByID(ctx, active.RepoID, id, url+"/paused", int(domain.WebhookContentTypeJSON), domain.WebhookFormatLegacy, true); err != nil {
		t.Fatal(err)
	}
	if n := send(); n != [2]int{2, 1} || len(*got) != 3 {
		t.Errorf("deliveries = %v with %d requests after activation, want [2 1] and 3", n, len(*got))
	}
}
