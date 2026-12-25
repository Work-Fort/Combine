package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const savedPolicyDoc = `{
	// kept
	"sibling": {"limit": 1},
	"groups": {"admin": ["kazw"], "ops": ["ops"], "readers": ["bot"]},
	"combine": [
		// everything
		{"id": "admins", "repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"id": "ops", "repo": "*", "principals": ["group:ops"], "capabilities": ["policy:onboard"]},
		// dropped
		{"repo": "*", "principals": ["group:readers"], "capabilities": ["policy:read"]},
	],
	"tests": [
		{"name": "admin", "principal": "kazw", "allow": ["combine:policy:admin"]},
		{"name": "outsider", "principal": "eve", "resource": {"repo": "app"}, "deny": ["combine:repo:read"]},
	],
}`

// sharedPolicyClient calls the shared policy API.
type sharedPolicyClient struct {
	t    *testing.T
	call func(user, method, path, body string) (int, string)
}

func (c *sharedPolicyClient) send(want int, user, method, path string, in, out proto.Message) string {
	c.t.Helper()
	body := ""
	if in != nil {
		body = mustWire(c.t, in)
	}
	code, resp := c.call(user, method, "/policy/shared"+path, body)
	if code != want {
		c.t.Fatalf("%s %s %s = %d, want %d: %s", user, method, path, code, want, resp)
	}
	if out != nil {
		if err := wire.Unmarshal([]byte(resp), out); err != nil {
			c.t.Fatalf("%s %s: %v: %s", method, path, err, resp)
		}
	}
	return resp
}

func (c *sharedPolicyClient) current() *policyv1.PolicySnapshot {
	c.t.Helper()
	var resp policyv1.GetPolicyResponse
	c.send(200, "kazw", "GET", "", nil, &resp)
	return resp.GetSnapshot()
}

func hujsonDraft(doc string) *policyv1.PolicyDraft {
	return &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Hujson{Hujson: doc}}
}

func structuredDraft(doc *policyv1.Policy) *policyv1.PolicyDraft {
	return &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Policy{Policy: doc}}
}

func newSavedPolicyClient(t *testing.T) *sharedPolicyClient {
	t.Helper()
	st := openTestStore(t)
	// The first save needs someone who may make it.
	first := &sharedPolicyClient{t, newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())}
	first.send(200, "root", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(savedPolicyDoc), BaseRevision: proto.Int64(0)}, nil)
	return &sharedPolicyClient{t, newPolicyAPIOn(t, st, policy.Bootstrap{}, log.Default())}
}

func TestSharedPolicySave(t *testing.T) {
	c := newSavedPolicyClient(t)
	snap := c.current()
	if snap.GetHujson() != savedPolicyDoc || snap.GetRevision().GetRevision() != 1 {
		t.Fatalf("a HuJSON draft is not stored as it is: %v", snap)
	}

	// A structured save keeps the other keys and the comments it can.
	doc := proto.CloneOf(snap.GetPolicy())
	doc.Rules = append(doc.Rules, &policyv1.Rule{Id: "star", Principals: []string{"root"}, Grants: []*policyv1.Grant{{Permission: "*"}}})
	doc.ServiceSettings = nil
	validated := &policyv1.ValidatePolicyResponse{}
	c.send(200, "bot", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: structuredDraft(doc)}, validated)
	var saved policyv1.ReplacePolicyResponse
	c.send(200, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(doc), BaseRevision: proto.Int64(1), Note: "why"}, &saved)
	if r := saved.GetReport(); !saved.GetSaved() || !r.GetValid() || r.GetCommentsDropped() != 1 || len(r.GetTests()) != 2 || !proto.Equal(r, validated.GetReport()) {
		t.Errorf("saved = %v\nvalidated = %v", &saved, validated)
	}
	if rev := saved.GetRevision(); rev.GetRevision() != 2 || rev.GetNote() != "why" || rev.GetCreatedBy() != "kazw" || rev.GetCreatedAt().AsTime().Year() < 2000 || rev.RolledBackFrom != nil {
		t.Errorf("revision = %v", rev)
	}
	snap = c.current()
	if !proto.Equal(snap.GetPolicy(), doc) || !proto.Equal(snap.GetRevision(), saved.GetRevision()) {
		t.Errorf("policy = %v, want %v", snap, doc)
	}
	for text, want := range map[string]bool{"// kept": true, `"sibling": {"limit": 1}`: true, "// everything": true, "// dropped": false, `"capabilities": ["*"]`: true} {
		if strings.Contains(snap.GetHujson(), text) != want {
			t.Errorf("source has %q = %t:\n%s", text, !want, snap.GetHujson())
		}
	}

	// The older routes read it, and their edits keep the rest.
	if code, body := c.call("ops", "POST", "/policy/rules", `{"repo":"app","principals":["dev"],"capabilities":["repo:read"]}`); code != http.StatusCreated {
		t.Fatalf("add rule = %d: %s", code, body)
	}
	if code, body := c.call("ops", "GET", "/policy/revisions/3", ""); code != 200 || !strings.Contains(body, `"tests"`) || strings.Contains(body, "sibling") {
		t.Errorf("older revision route = %d: %s", code, body)
	}
	if src := c.current().GetHujson(); !strings.Contains(src, "// kept") || !strings.Contains(src, "// everything") || !strings.Contains(src, `"outsider"`) {
		t.Errorf("source after an edit:\n%s", src)
	}
}

func TestSharedPolicySave_Refusals(t *testing.T) {
	c := newSavedPolicyClient(t)
	doc := c.current().GetPolicy()
	put := func(want int, user string, change func(p *policyv1.Policy), out proto.Message) string {
		t.Helper()
		next := proto.CloneOf(doc)
		change(next)
		return c.send(want, user, "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(next)}, out)
	}
	grant := func(permission string) func(p *policyv1.Policy) {
		return func(p *policyv1.Policy) {
			p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{"eve"}, Grants: []*policyv1.Grant{{Permission: permission}}})
		}
	}

	// Only policy:admin rolls back, and policy:onboard replaces too.
	for _, user := range []string{"bot", "ops", "scoped", "boss"} {
		if user != "ops" {
			put(403, user, grant("combine:issue:read"), nil)
		}
		c.send(403, user, "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1}, nil)
	}
	c.send(403, "boss", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: structuredDraft(doc)}, nil)

	// 400 and 404.
	c.send(400, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{}, nil)
	c.send(400, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(doc), Note: strings.Repeat("n", policy.MaxNoteLength+1)}, nil)
	c.send(400, "kazw", "POST", "/validate", &policyv1.ValidatePolicyRequest{}, nil)
	c.send(400, "kazw", "POST", "/rollback", &policyv1.RollbackPolicyRequest{}, nil)
	c.send(404, "kazw", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 9}, nil)
	if code, body := c.call("kazw", "PUT", "/policy/shared", "{"); code != 400 {
		t.Errorf("malformed body = %d: %s", code, body)
	}

	// 409, before anything else is looked at.
	c.send(409, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft("{"), BaseRevision: proto.Int64(7)}, nil)
	c.send(409, "kazw", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1, BaseRevision: proto.Int64(0)}, nil)

	// 422 with the reasons.
	for name, x := range map[string]struct {
		change func(p *policyv1.Policy)
		code   string
	}{
		"unknown permission": {grant("combine:repo:fly"), "unknown_permission"},
		"unknown bundle": {func(p *policyv1.Policy) {
			p.BundleAssignments = []*policyv1.BundleAssignment{{Bundle: "x", Principals: []string{"a"}}}
		}, "unknown_bundle"},
		"unknown team":        {func(p *policyv1.Policy) { p.Rules[2].Principals = []string{"team:x"} }, "unknown_team"},
		"wildcard":            {func(p *policyv1.Policy) { p.Rules[2].Principals = []string{"a*b"} }, "invalid_pattern"},
		"removes own access":  {func(p *policyv1.Policy) { p.Rules, p.Tests = p.Rules[1:], nil }, "removes_own_access"},
		"failing test":        {grant("combine:repo:read"), ""},
		"failing test of all": {func(p *policyv1.Policy) { p.Groups[0].Members = nil }, "removes_own_access"},
	} {
		var resp policyv1.ReplacePolicyResponse
		put(422, "kazw", x.change, &resp)
		if resp.GetSaved() || resp.GetRevision() != nil || resp.GetReport().GetValid() {
			t.Errorf("%s: %v", name, &resp)
		}
		found := x.code == ""
		for _, i := range resp.GetReport().GetIssues() {
			found = found || i.GetCode() == x.code && i.GetSeverity() == "error"
		}
		if !found {
			t.Errorf("%s: issues %v", name, resp.GetReport().GetIssues())
		}
		var checked policyv1.ValidatePolicyResponse
		next := proto.CloneOf(doc)
		x.change(next)
		c.send(200, "kazw", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: structuredDraft(next)}, &checked)
		if !proto.Equal(checked.GetReport(), resp.GetReport()) {
			t.Errorf("%s: validate says %v, save %v", name, checked.GetReport(), resp.GetReport())
		}
	}
	var resp policyv1.ReplacePolicyResponse
	c.send(422, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft("{\n]")}, &resp)
	if i := resp.GetReport().GetIssues(); len(i) != 1 || i[0].GetLine() != 2 {
		t.Errorf("syntax error: %v", i)
	}

	// The super admin group is for super admins only, also through validate.
	addSuper := func(p *policyv1.Policy) {
		p.Groups = append(p.Groups, &policyv1.Group{Name: policy.SuperAdminGroup, Members: []string{"sub-kazw"}})
	}
	put(403, "kazw", addSuper, nil)

	// The older routes run the tests too.
	if code, body := c.call("ops", "POST", "/policy/rules", `{"repo":"*","principals":["eve"],"capabilities":["repo:read"]}`); code != 400 || !strings.Contains(body, "outsider") {
		t.Errorf("edit that fails a test = %d: %s", code, body)
	}
	if rev := c.current().GetRevision().GetRevision(); rev != 1 {
		t.Errorf("a refused change was saved as revision %d", rev)
	}
}

func TestSharedPolicySave_ProtectedRules(t *testing.T) {
	c := newSavedPolicyClient(t)
	doc := c.current().GetPolicy()
	doc.Rules = append(doc.Rules,
		// Two repositories, so it is stored with grants.
		&policyv1.Rule{Id: "forge", Principals: []string{"group:leads"}, Grants: []*policyv1.Grant{
			{Permission: "combine:repo:forge_admin", Scope: map[string]string{"repo": "a"}},
			{Permission: "combine:repo:forge_admin", Scope: map[string]string{"repo": "b"}},
		}},
		&policyv1.Rule{Id: "devs", Principals: []string{"dev"}, Grants: []*policyv1.Grant{
			{Permission: "combine:repo:read", Scope: map[string]string{"repo": "a"}},
			{Permission: "combine:repo:read", Scope: map[string]string{"repo": "b"}},
		}})
	doc.Groups = append(doc.Groups, &policyv1.Group{Name: "leads"})
	c.send(200, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(doc)}, nil)

	// policy:onboard edits through the older routes.
	for _, x := range []struct {
		want               int
		method, path, body string
	}{
		{403, "DELETE", "/policy/rules/3?expected_revision=2", ""},
		{403, "PUT", "/policy/rules/3?expected_revision=2", `{"repo":"a","principals":["dev"],"capabilities":["repo:read"]}`},
		{403, "PUT", "/policy/groups/leads/members/dev", ""},
		{403, "POST", "/policy/rules", `{"principals":["dev"],"grants":[{"permission":"*:policy:admin"}]}`},
		{403, "POST", "/policy/rules", `{"principals":["dev"],"grants":[{"permission":"combine:repo:forge_admin","scope":{"repo":"a"}}]}`},
		{403, "POST", "/policy/rules", `{"principals":["group:leads"],"grants":[{"permission":"combine:repo:read"}]}`},
		{200, "DELETE", "/policy/rules/4?expected_revision=2", ""},
		{201, "POST", "/policy/rules", `{"principals":["dev"],"grants":[{"permission":"combine:*:read","scope":{"repo":"a"}}]}`},
	} {
		if code, body := c.call("ops", x.method, x.path, x.body); code != x.want {
			t.Errorf("%s %s %s = %d, want %d: %s", x.method, x.path, x.body, code, x.want, body)
		}
	}

	// What an onboarding caller may not do shows up in validate.
	var resp policyv1.ValidatePolicyResponse
	next := c.current().GetPolicy()
	next.Rules = next.Rules[1:]
	next.Tests = nil
	c.send(200, "ops", "POST", "/validate", &policyv1.ValidatePolicyRequest{Draft: structuredDraft(next)}, &resp)
	if i := resp.GetReport().GetIssues(); resp.GetReport().GetValid() || len(i) == 0 || i[0].GetCode() != "policy_admin_required" {
		t.Errorf("report = %v", resp.GetReport())
	}
}

func TestSharedPolicyRollback(t *testing.T) {
	c := newSavedPolicyClient(t)
	// Revision 2 changes a rule and another service's key.
	second := strings.Replace(strings.Replace(savedPolicyDoc, `"limit": 1`, `"limit": 2`, 1), `"readers": ["bot"]`, `"readers": ["bot", "x"]`, 1)
	c.send(200, "kazw", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(second)}, nil)

	var resp policyv1.RollbackPolicyResponse
	c.send(200, "kazw", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: 1, BaseRevision: proto.Int64(2), Note: "oops"}, &resp)
	if r := resp.GetRevision(); !resp.GetSaved() || r.GetRevision() != 3 || r.GetRolledBackFrom() != 1 || r.GetNote() != "oops" || len(resp.GetReport().GetTests()) != 2 || resp.GetReport().GetCommentsDropped() != 0 {
		t.Errorf("rollback = %v", &resp)
	}
	snap := c.current()
	if snap.GetRevision().GetRolledBackFrom() != 1 || len(snap.GetPolicy().GetGroups()[2].GetMembers()) != 1 {
		t.Errorf("current = %v", snap)
	}
	if src := snap.GetHujson(); !strings.Contains(src, `"limit": 2`) || !strings.Contains(src, "// dropped") {
		t.Errorf("source:\n%s", src)
	}

	// Tests of the old revision run now, and what it names must still exist.
	st := openTestStore(t)
	c = &sharedPolicyClient{t, newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())}
	for i, doc := range []string{
		`{"combine": [{"repo": "*", "principals": ["a"], "capabilities": ["gone:read"]}]}`,
		`{"tests": [{"principal": "a", "allow": ["combine:repo:read"]}]}`,
		`{}`,
	} {
		if _, err := policy.SaveSource(t.Context(), st, []byte(doc), &domain.PolicyRevision{Revision: int64(i + 1), CreatedBy: "me"}); err != nil {
			t.Fatal(err)
		}
	}
	for rev := int64(1); rev <= 2; rev++ {
		resp.Reset()
		c.send(422, "root", "POST", "/rollback", &policyv1.RollbackPolicyRequest{Revision: rev}, &resp)
		if r := resp.GetReport(); resp.GetSaved() || r.GetValid() || len(r.GetIssues())+len(r.GetTests()) != 1 {
			t.Errorf("rollback to %d = %v", rev, &resp)
		}
		if code, body := c.call("root", "POST", "/policy/rollback", `{"revision":`+string(rune('0'+rev))+`}`); code != 400 {
			t.Errorf("older rollback to %d = %d: %s", rev, code, body)
		}
	}
}

func TestSharedPolicySave_Delegated(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	c := &sharedPolicyClient{t, call}
	c.send(200, "root", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(savedPolicyDoc)}, nil)
	var current policyv1.GetPolicyResponse
	c.send(200, "ops", "GET", "", nil, &current)
	if !current.GetCanReplace() {
		t.Error("policy:onboard may not replace the policy")
	}
	edit := func(want int, base *int64, change func(p *policyv1.Policy)) string {
		t.Helper()
		next := proto.CloneOf(current.GetSnapshot().GetPolicy())
		change(next)
		return c.send(want, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{Draft: structuredDraft(next), BaseRevision: base}, nil)
	}
	ordinary := func(p *policyv1.Policy) {
		p.Groups = append(p.Groups, &policyv1.Group{Name: "devs", Members: []string{"dev"}})
		p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{"group:devs"}, Grants: []*policyv1.Grant{{Permission: "combine:repo:read"}}})
		p.Tests = append(p.Tests, &policyv1.AssertionTest{Principal: "dev", Resource: map[string]string{"repo": "a"}, Allow: []string{"combine:repo:read"}})
	}

	if body := edit(400, nil, ordinary); !strings.Contains(body, "base_revision") {
		t.Errorf("no base_revision: %s", body)
	}
	edit(409, proto.Int64(0), ordinary)
	edit(200, proto.Int64(1), ordinary)
	edit(409, proto.Int64(1), ordinary) // now stale
	c.send(200, "ops", "GET", "", nil, &current)
	snap := current.GetSnapshot()
	if snap.GetRevision().GetRevision() != 2 || snap.GetRevision().GetCreatedBy() != "ops" || !strings.Contains(snap.GetHujson(), "// kept") {
		t.Fatalf("saved = %v", snap)
	}

	refused := func() int {
		t.Helper()
		records, err := st.ListSuperAdminAudit(t.Context(), 500)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range records {
			if r.Result == domain.SuperAdminAuditRefused && r.ActorName == "ops" && r.Action == "PUT /api/v1/policy/shared" {
				n++
			}
		}
		return n
	}
	before := refused()
	rule := func(principal string) func(p *policyv1.Policy) {
		return func(p *policyv1.Policy) {
			p.Rules = append(p.Rules, &policyv1.Rule{Principals: []string{principal}, Grants: []*policyv1.Grant{{Permission: "combine:issue:read"}}})
		}
	}
	changes := []func(p *policyv1.Policy){
		func(p *policyv1.Policy) { p.Rules = p.Rules[1:] },
		func(p *policyv1.Policy) { p.Tests = p.Tests[1:] },
		func(p *policyv1.Policy) { p.Groups[0].Members = append(p.Groups[0].Members, "dev") },
		rule("group:ops"),
		rule("kazw"),
	}
	for _, change := range changes {
		edit(403, proto.Int64(2), change)
	}
	// Other services' keys can only change in a HuJSON draft.
	c.send(403, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{
		Draft: hujsonDraft(strings.Replace(snap.GetHujson(), `"limit": 1`, `"limit": 2`, 1)), BaseRevision: proto.Int64(2),
	}, nil)
	if n := refused() - before; n != len(changes)+1 {
		t.Errorf("%d refusals audited, want %d", n, len(changes)+1)
	}
	if rev := c.current().GetRevision().GetRevision(); rev != 2 {
		t.Errorf("a refused change was saved as revision %d", rev)
	}
}

// Without a policy in the database, a delegated admin has nothing to edit.
func TestSharedPolicySave_DelegatedFilePolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(savedPolicyDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	st := openTestStore(t)
	file, err := policy.NewReloader(t.Context(), path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	provider := policy.NewProvider(st, file, policy.Bootstrap{})
	send := func(method, body string) (int, string) {
		req := httptest.NewRequestWithContext(t.Context(), method, "/policy/shared", strings.NewReader(body))
		ctx := policy.WithProviderContext(domain.WithStoreContext(req.Context(), st), provider)
		ctx = auth.ContextWithIdentity(ctx, auth.Identity{Subject: "ops", Username: "ops"})
		w := httptest.NewRecorder()
		router := mux.NewRouter()
		RegisterSharedPolicyRoutes(router)
		router.ServeHTTP(w, req.WithContext(ctx))
		return w.Code, w.Body.String()
	}
	code, body := send("GET", "")
	var resp policyv1.GetPolicyResponse
	if err := wire.Unmarshal([]byte(body), &resp); code != 200 || err != nil || resp.GetCanReplace() {
		t.Errorf("GET = %d, %v: %s", code, err, body)
	}
	if code, body := send("PUT", mustWire(t, &policyv1.ReplacePolicyRequest{Draft: hujsonDraft(savedPolicyDoc), BaseRevision: proto.Int64(0)})); code != http.StatusConflict {
		t.Errorf("PUT = %d: %s", code, body)
	}
}

// An admin is protected under their ID and their username, whichever the policy
// names, on every route.
func TestPolicyDelegated_IdentityNames(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	doc := `{
		"groups": {"by-id": ["sub-kazw", "x"], "by-name": ["boss", "x"], "plain": ["x"]},
		"combine": [
			{"repo": "*", "principals": ["kazw", "sub-boss"], "capabilities": ["policy:admin"]},
			{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]},
		],
	}`
	if code, body := call("root", "PUT", "/policy", doc); code != 200 {
		t.Fatalf("PUT = %d: %s", code, body)
	}
	for _, id := range []string{"kazw", "boss"} {
		if _, err := st.UpsertIdentity(t.Context(), "sub-"+id, id, id, domain.IdentityTypeUser); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []struct {
		want               int
		method, path, body string
	}{
		{403, "POST", "/policy/rules", `{"repo":"a","principals":["sub-kazw"],"capabilities":["repo:read"]}`},
		{403, "POST", "/policy/rules", `{"repo":"a","principals":["boss"],"capabilities":["repo:read"]}`},
		{403, "POST", "/policy/rules", `{"repo":"a","principals":["group:by-id"],"capabilities":["repo:read"]}`},
		{403, "PUT", "/policy/groups/plain/members/sub-kazw", ""},
		{403, "PUT", "/policy/groups/plain/members/boss", ""},
		{403, "PUT", "/policy/groups/by-id/members/y", ""},
		{403, "DELETE", "/policy/groups/by-name/members/x", ""},
		{403, "DELETE", "/policy/groups/by-name", ""},
		{200, "PUT", "/policy/groups/plain/members/y", ""},
		{201, "POST", "/policy/rules", `{"repo":"a","principals":["group:plain"],"capabilities":["repo:read"]}`},
	} {
		if code, body := call("ops", x.method, x.path, x.body); code != x.want {
			t.Errorf("%s %s %s = %d, want %d: %s", x.method, x.path, x.body, code, x.want, body)
		}
	}
}
