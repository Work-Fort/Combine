package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestPolicyAPI_BundleAssignments(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true}, log.Default())
	expect := func(want int, user, method, path, body string) string {
		t.Helper()
		code, got := call(user, method, path, body)
		if code != want {
			t.Fatalf("%s %s %s = %d, want %d: %s", user, method, path, code, want, got)
		}
		return got
	}
	const doc = `{"groups": {"g": ["x"]}, "combine": [{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]}],
		"bundle_assignments": [{"id": "a", "bundle": "auditor", "principals": ["bot"]}]}`

	// Before the first fetch, nothing is granted and nothing can be assigned.
	if got := expect(400, "root", "PUT", "/policy", doc); !strings.Contains(got, "never been fetched") {
		t.Errorf("error = %s", got)
	}
	if err := st.ReplacePolicyBundles(context.Background(), `{"version": "v1", "max_age": "900s",
		"bundles": [{"name": "auditor", "grants": [{"permission": "*:policy:read"}]}, {"name": "reader", "grants": [{"permission": "*:*:read"}]}],
		"assignments": [{"id": "c", "bundle": "auditor", "principals": ["kazw"]}]}`, time.Now()); err != nil {
		t.Fatal(err)
	}
	expect(200, "root", "PUT", "/policy", doc)
	expect(200, "bot", "GET", "/policy", "")    // Combine's own assignment
	expect(200, "kazw", "GET", "/policy", "")   // Hive's
	expect(403, "scoped", "GET", "/policy", "") // kazw's key without the scope
	expect(403, "adm", "GET", "/policy", "")    // nobody's
	expect(403, "bot", "PUT", "/policy", doc)   // reading only
	expect(400, "root", "PUT", "/policy", strings.Replace(doc, `"auditor"`, `"nope"`, 1))

	// Editing a group or rule keeps the assignments.
	expect(200, "ops", "PUT", "/policy/groups/g/members/y", "")
	var resp policyv1.GetPolicyResponse
	if err := wire.Unmarshal([]byte(expect(200, "bot", "GET", "/policy/shared", "")), &resp); err != nil {
		t.Fatal(err)
	}
	if a := resp.GetSnapshot().GetPolicy().GetBundleAssignments(); len(a) != 1 || a[0].GetId() != "a" || a[0].GetPrincipals()[0] != "bot" {
		t.Errorf("assignments = %v", a)
	}
}
