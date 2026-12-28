package web

import (
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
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

	// ProtoJSON leaves out empty fields, also the list of events.
	for query, want := range map[string]*combinev1.UpstreamEventPage{"": {}, "?after=7": {NextAfter: 7}} {
		var page combinev1.UpstreamEventPage
		resp := expect(200, "bot", "GET", "/repos/org/app/upstream/events"+query, "")
		if err := wire.Unmarshal([]byte(resp), &page); err != nil || !proto.Equal(&page, want) {
			t.Errorf("empty feed%s = %s, %v", query, resp, err)
		}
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
