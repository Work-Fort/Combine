package web

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// The answers of api_policy.go before they had Proto types.

type policyRevisionResponse struct {
	Revision  int64           `json:"revision"`
	SHA256    string          `json:"sha256"`
	CreatedBy string          `json:"created_by"`
	Note      string          `json:"note"`
	CreatedAt time.Time       `json:"created_at"`
	Policy    json.RawMessage `json:"policy,omitempty"`
	Warnings  []string        `json:"warnings,omitempty"`
}

type policyResponse struct {
	Source   policy.Source   `json:"source"`
	Revision int64           `json:"revision"`
	Policy   json.RawMessage `json:"policy"`
	Warnings []string        `json:"warnings,omitempty"`
}

type policyRuleResponse struct {
	Index int `json:"index"`
	policy.Rule
}

type policyAuditResponse struct {
	ID             string    `json:"id"`
	ActorID        string    `json:"actor_id"`
	ActorName      string    `json:"actor_name"`
	AuthMethod     string    `json:"auth_method"`
	Action         string    `json:"action"`
	Result         string    `json:"result"`
	Detail         string    `json:"detail"`
	PolicyRevision int64     `json:"policy_revision"`
	CreatedAt      time.Time `json:"created_at"`
}

type policyTeam struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Members     int    `json:"members"`
}

type policyTeamsResponse struct {
	State        policy.TeamState `json:"state"`
	GrantsActive bool             `json:"grants_active"`
	ETag         string           `json:"etag"`
	LastSuccess  *time.Time       `json:"last_success"`
	AgeSeconds   *int64           `json:"age_seconds"`
	LastAttempt  *time.Time       `json:"last_attempt"`
	LastError    string           `json:"last_error"`
	Interval     string           `json:"interval"`
	StaleAfter   string           `json:"stale_after"`
	Teams        []policyTeam     `json:"teams"`
	Warnings     []string         `json:"warnings"`
}

// fullPolicyDoc has every field of a document, and text that JSON escapes.
const fullPolicyDoc = `{
	// kept
	"groups": {"b<&>": ["x", "y"], "a": [], "none": null},
	"combine": [
		{"id": "r1", "description": "d", "repo": "app", "principals": ["group:a"], "capabilities": ["repo:write"], "branches": ["main"]},
		{"repo": "*", "principals": ["x"], "capabilities": ["*"]},
		{"principals": ["y"], "grants": [{"permission": "repo:read"}, {"permission": "repo:write", "scope": {"repo": "app", "branch": "main"}}]},
	],
	"bundle_assignments": [{"id": "i", "bundle": "reader", "principals": ["x"], "scope": {"repo": "app"}, "description": "d"}],
	"tests": [{"name": "n", "principal": "x", "resource": {"repo": "app"}, "allow": ["repo:read"], "deny": ["policy:admin"]}],
}`

func TestPolicyAnswersStayPlain(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 5e8, time.UTC)
	pol, err := policy.Parse([]byte(fullPolicyDoc))
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := pol.Canonical()
	if err != nil {
		t.Fatal(err)
	}

	// With the document: a full one, an empty one, and one that is no longer valid.
	const invalid = `{"combine":[{"repo":"app","old":true}],"other":1}`
	for source, doc := range map[string]string{fullPolicyDoc: string(canonical), `{}`: `{"groups":{},"combine":[]}`, invalid: invalid, "": ""} {
		for _, warnings := range [][]string{nil, {"w <1>"}} {
			stored := &domain.PolicyRevision{Revision: 1 << 60, SHA256: "s", CreatedBy: "kaz", CreatedAt: now, PolicyJSON: source}
			m, got := revisionToProto(stored)
			m.Warnings = warnings
			sameDocument(t, policyRevisionResponse{
				Revision: 1 << 60, SHA256: "s", CreatedBy: "kaz", CreatedAt: now, Policy: json.RawMessage(doc), Warnings: warnings,
			}, m, got)
			if doc != "" {
				sameDocument(t, policyResponse{Source: "database", Policy: json.RawMessage(doc), Warnings: warnings},
					&combinev1.CombinePolicy{Source: "database", Warnings: warnings}, json.RawMessage(doc))
			}
		}
	}

	rules := []policyRuleResponse{}
	answer := &combinev1.ListCombinePolicyRulesResponse{Source: "file"}
	samePlain(t, map[string]any{"source": "file", "revision": 0, "rules": rules, "warnings": []string{}}, answer)
	for i, r := range pol.Clone().Combine {
		rules = append(rules, policyRuleResponse{i, r})
		answer.Rules = append(answer.Rules, ruleEntryToProto(i, r))
	}
	samePlain(t, map[string]any{"source": "file", "revision": 0, "rules": rules, "warnings": []string{}}, answer)

	for _, groups := range []map[string][]string{{}, pol.Clone().Groups} {
		samePlain(t, map[string]any{"source": "file", "revision": 3, "groups": groups},
			&combinev1.ListCombinePolicyGroupsResponse{Source: "file", Revision: 3, Groups: groupsToProto(groups)})
	}

	samePlainFor(t, func(a *domain.SuperAdminAudit) policyAuditResponse { return policyAuditResponse(*a) }, auditToProto, &domain.SuperAdminAudit{})
}

// sameDocument is samePlain for writePolicyDocument.
func sameDocument(t *testing.T, before any, m proto.Message, doc json.RawMessage) {
	t.Helper()
	want, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	writePolicyDocument(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil), 200, m, doc)
	if got := rec.Body.Bytes(); rec.Code != 200 || !reflect.DeepEqual(decodeAny(t, got), decodeAny(t, want)) {
		t.Errorf("got %d %s\nwant %s", rec.Code, got, want)
	}
}

func TestPolicyTeamsStayPlain(t *testing.T) {
	settings := domain.TeamSyncSettings{Interval: 5 * time.Minute, StaleAfter: time.Hour}
	samePlain(t, policyTeamsResponse{State: policy.TeamsNeverSynced, Interval: "5m0s", StaleAfter: "1h0m0s", Teams: []policyTeam{}, Warnings: []string{}},
		teamSyncToProto(policy.TeamsNeverSynced, domain.TeamDirectory{}, settings, nil))

	checked, tried, age := time.Now().Add(-90*time.Second).UTC(), time.Now().UTC(), int64(90)
	dir := domain.TeamDirectory{
		ETag: "e", CheckedAt: checked, LastAttemptAt: tried, LastError: "x",
		Teams: []domain.Team{{Slug: "core", DisplayName: "Core", Members: make([]domain.TeamMember, 2)}, {Slug: "none"}},
	}
	got := teamSyncToProto(policy.TeamsActive, dir, settings, []string{"w"})
	if a := got.GetAgeSeconds(); a < 90 || a > 100 {
		t.Errorf("age = %d", a)
	}
	got.AgeSeconds = proto.Int32(90)
	samePlain(t, policyTeamsResponse{
		State: policy.TeamsActive, GrantsActive: true, ETag: "e", LastSuccess: &checked, AgeSeconds: &age, LastAttempt: &tried, LastError: "x",
		Interval: "5m0s", StaleAfter: "1h0m0s", Teams: []policyTeam{{"core", "Core", 2}, {"none", "", 0}}, Warnings: []string{"w"},
	}, got)
	dir.CheckedAt = time.Now()
	if got := teamSyncToProto(policy.TeamsActive, dir, settings, nil); got.AgeSeconds == nil || got.GetAgeSeconds() != 0 {
		t.Errorf("age just after a sync = %v, want 0", got.AgeSeconds)
	}
}

// The type of the policy field reads every document that is valid.
func TestPolicyDocumentHasType(t *testing.T) {
	doc, err := policy.CanonicalSource(strings.Replace(fullPolicyDoc, `, "none": null`, "", 1))
	if err != nil {
		t.Fatal(err)
	}
	var m combinev1.CombinePolicyDocument
	if err := wire.Unmarshal(doc, &m); err != nil {
		t.Fatal(err)
	}
	strict := wire.UnmarshalOptions
	strict.DiscardUnknown = false
	if err := strict.Unmarshal(doc, &combinev1.CombinePolicyDocument{}); err != nil {
		t.Error(err)
	}
	if back, err := appendPlain(nil, m.GetCombine()[2].GetGrants()[1].ProtoReflect()); err != nil || !strings.Contains(string(back), `"scope":{"branch":"main","repo":"app"}`) {
		t.Errorf("grant = %s, %v", back, err)
	}
}

func TestPolicyBodies(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	expect := func(want int, user, method, path, body string) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want {
			t.Errorf("%s %s %s %s = %d, want %d: %s", user, method, path, body, got, want, resp)
		}
		return resp
	}
	doc := strings.Replace(apiPolicyDoc, `"bots": []`, "\n// the machines\n"+`"bots": []`, 1)
	if _, err := policy.SaveSource(t.Context(), st, []byte(doc), &domain.PolicyRevision{Revision: 1, CreatedBy: "test"}); err != nil {
		t.Fatal(err)
	}

	// Misspelled fields would widen a rule, so they are refused at any depth.
	const rule = `"principals":["bot"]`
	for _, bad := range []string{
		"", "null", "[]", `{"repo":"app",` + rule + `,"capabilities":["repo:write"],"branchs":["main"]}`,
		`{"repo":"app",` + rule + `,"capabilities":["repo:write"],"index":0}`,
		`{` + rule + `,"grants":[{"permission":"repo:write","scopes":{"repo":"app"}}]}`,
		`{` + rule + `,"grants":[null]}`,
		`{"repo":"app",` + rule + `,"capabilities":["repo:write"],"branches":["main"],"Branches":["*"]}`,
	} {
		expect(400, "root", "POST", "/policy/rules", bad)
		expect(400, "root", "PUT", "/policy/rules/0?expected_revision=1", bad)
	}
	if got := expect(200, "root", "GET", "/policy", ""); !strings.Contains(got, `"revision":1,`) {
		t.Errorf("a refused rule was saved: %s", got)
	}
	// In another case they count, as before.
	expect(201, "root", "POST", "/policy/rules", `{"repo":"app",`+rule+`,"capabilities":["repo:write"],"Branches":["main"]}`)
	expect(201, "root", "POST", "/policy/rules", `{`+rule+`,"grants":[{"permission":"repo:read","Scope":{"repo":"lib"}}]}`)
	got := expect(200, "root", "GET", "/policy/rules", "")
	for _, want := range []string{`{"index":0,`, `"branches":["main"]`, `"grants":[{"permission":"repo:read","scope":{"repo":"lib"}}]`} {
		if !strings.Contains(got, want) {
			t.Errorf("rules have no %s: %s", want, got)
		}
	}

	// Edits keep the comments of groups.
	rev, err := st.GetPolicyRevision(t.Context(), 3)
	if err != nil || !strings.Contains(rev.PolicyJSON, "// the machines") {
		t.Errorf("stored = %+v, %v", rev, err)
	}

	for _, bad := range []string{"", "null", "{}", `{"revision":0}`, `{"revision":-1}`, `{"revision":"x"}`} {
		expect(400, "root", "POST", "/policy/rollback", bad)
	}
	expect(400, "root", "POST", "/policy/groups", `{"members":["x"]}`)
	expect(201, "root", "POST", "/policy/groups", `{"name":"g"}`)
	if got := expect(200, "root", "GET", "/policy/groups", ""); !strings.Contains(got, `"g":[]`) {
		t.Errorf("groups = %s", got)
	}

	// The check says no in words, and tells only policy:admin about the admins
	// of the start options.
	const check = `{"username":"nobody","capability":"repo:write","repo":"app"}`
	for user, admin := range map[string]bool{"ops": false, "kazw": true} {
		var fields map[string]any
		if err := json.Unmarshal([]byte(expect(200, user, "POST", "/policy/check", check)), &fields); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"allowed": false, "super_admin": false, "teams": []any{}, "subject": "", "username": "nobody", "source": "database", "revision": float64(4),
		}
		if admin {
			want["bootstrap_admin"], want["allowed_by_rules"] = false, false
		}
		if !reflect.DeepEqual(fields, want) {
			t.Errorf("check as %s = %v, want %v", user, fields, want)
		}
	}
}
