package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const sharedPolicyDoc = `{
	"groups": {"readers": ["bot"], "admin": ["kazw"]},
	"combine": [
		{"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["group:readers"], "capabilities": ["policy:read"]},
		{"repo": "flow", "principals": ["ops"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["ops"], "capabilities": ["repo:write"], "branches": ["feat/*", "fix/*"]},
	],
}`

func TestSharedPolicyAPI(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	get := func(want int, user, path string, m proto.Message) {
		t.Helper()
		code, body := call(user, "GET", "/policy/shared"+path, "")
		if code != want {
			t.Fatalf("%s GET %s = %d, want %d: %s", user, path, code, want, body)
		}
		if m != nil {
			if err := wire.Unmarshal([]byte(body), m); err != nil {
				t.Fatalf("GET %s: %v: %s", path, err, body)
			}
		}
	}

	// Without a saved policy there is no revision, only the source.
	var current policyv1.GetPolicyResponse
	get(200, "root", "", &current)
	if s := current.GetSnapshot(); s.GetRevision().GetRevision() != 0 || s.GetHujson() == "" || !current.GetCanReplace() {
		t.Errorf("bootstrap policy = %v", &current)
	}

	if code, body := call("root", "PUT", "/policy?note=first", sharedPolicyDoc); code != 200 {
		t.Fatalf("PUT = %d: %s", code, body)
	}

	for _, path := range []string{"", "/capabilities", "/revisions", "/revisions/1"} {
		get(200, "bot", path, nil)    // policy:read
		get(403, "ops", path, nil)    // "*" on one repository
		get(403, "scoped", path, nil) // an admin's key without the scope
		get(403, "boss", path, nil)   // no rule at all
	}

	current.Reset()
	get(200, "bot", "", &current)
	if current.GetCanReplace() {
		t.Error("policy:read may replace the policy")
	}
	snap := current.GetSnapshot()
	sum := sha256.Sum256([]byte(snap.GetHujson()))
	if rev := snap.GetRevision(); rev.GetRevision() != 1 || rev.GetCreatedBy() != "root" || rev.GetNote() != "first" ||
		rev.GetCreatedAt() == nil || rev.GetSha256() != hex.EncodeToString(sum[:]) {
		t.Errorf("revision = %v", rev)
	}
	if _, err := policy.Parse([]byte(snap.GetHujson())); err != nil {
		t.Errorf("source: %v", err)
	}
	groups, rules := snap.GetPolicy().GetGroups(), snap.GetPolicy().GetRules()
	if len(groups) != 2 || groups[0].GetName() != "admin" || groups[1].GetMembers()[0] != "bot" {
		t.Errorf("groups = %v", groups)
	}
	if len(rules) != 4 {
		t.Fatalf("rules = %v", rules)
	}
	if g := rules[0].GetGrants(); len(g) != 1 || g[0].GetPermission() != "*" || len(g[0].GetScope()) != 0 || rules[0].GetPrincipals()[0] != "group:admin" {
		t.Errorf("unscoped rule = %v", rules[0])
	}
	if len(rules[2].GetGrants()) < 2 {
		t.Errorf("scoped * = %v", rules[2])
	}
	for _, g := range rules[2].GetGrants() {
		if g.GetPermission() == "*" || g.GetPermission() == "combine:repo:forge_admin" || g.GetScope()["repo"] != "flow" {
			t.Errorf("scoped * has the grant %v", g)
		}
	}
	if g := rules[3].GetGrants(); len(g) != 2 || g[0].GetScope()["branch"] != "feat/*" || g[1].GetScope()["branch"] != "fix/*" {
		t.Errorf("rule with branches = %v", rules[3])
	}

	current.Reset()
	get(200, "kazw", "", &current)
	if !current.GetCanReplace() {
		t.Error("an admin may not replace the policy")
	}

	var caps policyv1.ListCapabilitiesResponse
	get(200, "bot", "/capabilities", &caps)
	if len(caps.GetCapabilities()) != len(policy.KnownCapabilities) || len(caps.GetScopeKeys()) != 3 {
		t.Errorf("capabilities = %v", &caps)
	}
}

func TestSharedPolicyAPI_Revisions(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	for i := int64(1); i <= 5; i++ {
		rev := &domain.PolicyRevision{Revision: i, PolicyJSON: `{}`, SHA256: "h", CreatedBy: "me"}
		if i == 2 {
			rev.PolicyJSON = `{"combine": [{"repo": "*", "principals": ["a"], "capabilities": ["gone:read"]}]}`
		}
		if err := st.CreatePolicyRevision(context.Background(), rev); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		query, want string
		next        int64
	}{
		{"", "[5 4 3 2 1]", 0},
		{"?limit=2", "[5 4]", 4},
		{"?limit=2&before=4", "[3 2]", 2},
		{"?limit=2&before=2", "[1]", 0},
		{"?limit=5", "[5 4 3 2 1]", 0},
		{"?before=1", "[]", 0},
		{"?limit=999999", "[5 4 3 2 1]", 0},
	} {
		code, body := call("root", "GET", "/policy/shared/revisions"+c.query, "")
		var resp policyv1.ListPolicyRevisionsResponse
		if err := wire.Unmarshal([]byte(body), &resp); code != 200 || err != nil {
			t.Fatalf("%q = %d, %v: %s", c.query, code, err, body)
		}
		got := []int64{}
		for _, r := range resp.GetRevisions() {
			got = append(got, r.GetRevision())
		}
		if fmt.Sprint(got) != c.want || resp.GetNextBefore() != c.next || (resp.NextBefore != nil) != (c.next != 0) {
			t.Errorf("%q = %v, next %v; want %s, next %d", c.query, got, resp.NextBefore, c.want, c.next)
		}
	}

	for path, want := range map[string]int{
		"?limit=0": 400, "?limit=x": 400, "?before=0": 400, "?before=-1": 400,
		"/1": 200, "/6": 404, "/99999999999999999999": 400,
	} {
		if code, body := call("root", "GET", "/policy/shared/revisions"+path, ""); code != want {
			t.Errorf("%s = %d, want %d: %s", path, code, want, body)
		}
	}

	// A revision that no longer validates still shows its source.
	code, body := call("root", "GET", "/policy/shared/revisions/2", "")
	var resp policyv1.GetPolicyRevisionResponse
	if err := wire.Unmarshal([]byte(body), &resp); code != 200 || err != nil {
		t.Fatalf("revision 2 = %d, %v: %s", code, err, body)
	}
	if s := resp.GetSnapshot(); s.GetPolicy() != nil || s.GetHujson() == "" || s.GetRevision().GetRevision() != 2 {
		t.Errorf("invalid revision = %v", s)
	}
}
