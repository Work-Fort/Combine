package web

import (
	"encoding/json"
	"fmt"
	"testing"

	"charm.land/log/v2"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestWebhookAPI_Redeliver(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	expect := func(want int, user, path string) map[string]any {
		t.Helper()
		got, resp := call(user, "POST", path, "")
		if got != want {
			t.Fatalf("%s: POST %s = %d, want %d: %s", user, path, got, want, resp)
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(resp), &m)
		return m
	}
	if code, resp := call("root", "POST", "/repos", `{"name":"org/hooked"}`); code != 201 {
		t.Fatalf("create = %d %s", code, resp)
	}
	repo, err := st.GetRepoByName(t.Context(), "org/hooked")
	if err != nil {
		t.Fatal(err)
	}
	// The address rules refuse this URL, so redeliveries fail at once.
	hook, err := st.CreateWebhook(t.Context(), repo.ID, "http://127.0.0.1:1/hook", 0, "legacy", true)
	if err != nil {
		t.Fatal(err)
	}
	add := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		if err := st.CreateWebhookDelivery(t.Context(), id, hook, 1, "u", "POST", nil, "", "{}", 502, "", "", nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := add()
	base := fmt.Sprintf("/repos/org/hooked/webhooks/%d/deliveries", hook)
	one := fmt.Sprintf("%s/%s/redeliver", base, first)
	const query = "/redeliver?failed=true&since=2026-01-01T00:00:00Z"

	expect(403, "bot", one)
	expect(403, "bot", base+query)
	expect(404, "root", fmt.Sprintf("%s/%s/redeliver", base, uuid.New()))
	expect(400, "root", base+"/nonsense/redeliver")
	expect(404, "root", fmt.Sprintf("/repos/org/hooked/webhooks/%d/deliveries/%s/redeliver", hook+1, first))
	expect(400, "root", base+"/redeliver")
	expect(400, "root", base+"/redeliver?since=2026-01-01T00:00:00Z")
	expect(400, "root", base+"/redeliver?failed=true")
	expect(400, "root", base+"/redeliver?failed=true&since=yesterday")
	if ds, err := st.ListWebhookDeliveriesByWebhookID(t.Context(), hook); err != nil || len(ds) != 1 {
		t.Fatalf("refused requests left %d deliveries (%v), want 1", len(ds), err)
	}

	got := expect(200, "root", one)
	if got["redelivered_from"] != first.String() || got["delivery_id"] == first.String() || got["success"] != false ||
		got["response_status"] != 0.0 || got["error"] != "webhook URL cannot resolve to private or internal IP addresses" {
		t.Errorf("redelivery = %v", got)
	}

	add()
	got = expect(200, "root", base+query)
	// The new delivery and the failed redelivery are sent; the first is skipped.
	if got["sent"] != 0.0 || got["failed"] != 2.0 || got["skipped"] != 1.0 || got["remaining"] != 0.0 {
		t.Errorf("bulk = %v", got)
	}

	// An inactive webhook gets neither form.
	setActive := func(active bool) {
		t.Helper()
		if err := st.UpdateWebhookByID(t.Context(), repo.ID, hook, "http://127.0.0.1:1/hook", 0, "legacy", active); err != nil {
			t.Fatal(err)
		}
	}
	setActive(false)
	for _, path := range []string{one, base + query} {
		if got := expect(409, "root", path); got["error"] != backend.ErrWebhookInactive.Error() {
			t.Errorf("%s to an inactive webhook = %v", path, got)
		}
	}
	if ds, err := st.ListWebhookDeliveriesByWebhookID(t.Context(), hook); err != nil || len(ds) != 5 {
		t.Errorf("%d deliveries (%v), want 5", len(ds), err)
	}
	setActive(true)
	expect(200, "root", one)
}
