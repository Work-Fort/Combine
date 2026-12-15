package web

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUpstreamEventsAPI(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	expect := func(want int, user, method, path, body string) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want {
			t.Errorf("%s %s %s = %d, want %d: %s", user, method, path, got, want, resp)
		}
		return resp
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read"]}]}`)
	expect(201, "root", "POST", "/repos", `{"name":"org/app"}`)
	expect(201, "root", "POST", "/repos", `{"name":"private/app"}`)

	// Reading needs repo:read, changing the setting repo:admin.
	expect(403, "ops", "GET", "/repos/org/app/upstream/events", "")
	expect(403, "bot", "GET", "/repos/private/app/upstream/events", "")
	expect(403, "bot", "PATCH", "/repos/org/app/upstream", `{"upstream_events":true}`)
	expect(404, "root", "GET", "/repos/org/none/upstream/events", "")
	for _, q := range []string{"after=-1", "after=x", "limit=0", "limit=501", "limit=x"} {
		expect(400, "bot", "GET", "/repos/org/app/upstream/events?"+q, "")
	}

	var page map[string]any
	if err := json.Unmarshal([]byte(expect(200, "bot", "GET", "/repos/org/app/upstream/events?after=7", "")), &page); err != nil {
		t.Fatal(err)
	}
	events, ok := page["events"].([]any)
	if !ok || len(events) != 0 || page["feed_id"] != "" || page["next_after"] != 7.0 || page["latest_seq"] != 0.0 || page["oldest_seq"] != 0.0 || page["has_more"] != false {
		t.Errorf("empty feed = %v", page)
	}

	if resp := expect(200, "bot", "GET", "/repos/org/app/upstream", ""); !strings.Contains(resp, `"upstream_events":false`) || !strings.Contains(resp, `"release_workflow":"Release"`) {
		t.Errorf("default settings = %s", resp)
	}
	expect(400, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_events":true}`) // no upstream_url
}

func TestTrunkForcePushSettingAPI(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	expect := func(want int, user, method, path, body, contains string) {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want || !strings.Contains(resp, contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, got, want, contains, resp)
		}
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read", "repo:write", "pr:write"]}]}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/app"}`, "")

	const on = `{"allow_trunk_force_push":true}`
	expect(200, "bot", "GET", "/repos/org/app/upstream", "", `"allow_trunk_force_push":false`)
	expect(403, "bot", "PATCH", "/repos/org/app/upstream", on, "")
	expect(200, "bot", "GET", "/repos/org/app/upstream", "", `"allow_trunk_force_push":false`)
	expect(200, "root", "PATCH", "/repos/org/app/upstream", on, `"allow_trunk_force_push":true`)
	expect(200, "bot", "GET", "/repos/org/app", "", `"upstream_allow_trunk_force_push":true`)
}
