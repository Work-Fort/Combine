package web

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

// evalCaller returns a function that evaluates a request with an expected status.
func evalCaller(t *testing.T, call func(user, method, path, body string) (int, string)) func(want int, user, body string) *policyv1.EvalPolicyResponse {
	return func(want int, user, body string) *policyv1.EvalPolicyResponse {
		t.Helper()
		code, got := call(user, "POST", "/policy/shared/eval", body)
		if code != want {
			t.Fatalf("%s eval %s = %d, want %d: %.300s", user, body, code, want, got)
		}
		var resp policyv1.EvalPolicyResponse
		if code == 200 {
			if err := wire.Unmarshal([]byte(got), &resp); err != nil {
				t.Fatal(err)
			}
		}
		return &resp
	}
}

func evalNames(resp *policyv1.EvalPolicyResponse) string {
	names := []string{}
	for _, d := range resp.GetDecisions() {
		names = append(names, d.GetPrincipal())
	}
	return strings.Join(names, " ")
}

func TestSharedPolicyAPI_Eval(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	eval := evalCaller(t, call)
	put := func(doc string) {
		t.Helper()
		if code, body := call("root", "PUT", "/policy", doc); code != 200 {
			t.Fatalf("PUT = %d: %s", code, body)
		}
	}
	put(sharedPolicyDoc)

	eval(403, "ops", `{"permission": "repo:read"}`)
	eval(403, "scoped", `{"permission": "repo:read"}`)
	for _, body := range []string{
		`{`, `{}`, `{"principal": ""}`, `{"permission": "nope:read"}`, `{"permission": "*"}`, `{"permission": "combine:*:read"}`,
		`{"permission": "flow:repo:read"}`, `{"principal": "team:x", "permission": "repo:read"}`, `{"principal": "group:admin"}`,
		`{"permission": "repo:read", "anywhere": true, "resource": {"repo": "x"}}`,
		`{"permission": "repo:read", "resource": {"project": "x"}}`,
		`{"permission": "repo:read", "limit": 0}`, `{"permission": "repo:read", "page_token": "x"}`,
		`{"permission": "repo:read", "draft": {"hujson": "{"}}`, `{"permission": "repo:read", "draft": {"policy": {}}}`,
	} {
		eval(400, "bot", body)
	}

	// One decision, by alias and canonical name.
	for _, name := range []string{"repo:write", "combine:repo:write"} {
		resp := eval(200, "bot", `{"principal": "ops", "permission": "`+name+`", "resource": {"repo": "flow", "branch": "fix/1"}}`)
		if len(resp.GetDecisions()) != 1 || resp.GetPermission() != "combine:repo:write" || resp.GetRevision() != 1 || resp.GetResource()["repo"] != "flow" || resp.Total != nil {
			t.Fatalf("eval = %v", resp)
		}
		if d := resp.GetDecisions()[0]; !d.GetAllowed() || d.GetPermission() != "combine:repo:write" || len(d.GetSources()) != 2 || d.GetSources()[1].GetRule() != "rules[3]" {
			t.Errorf("decision = %v", d)
		}
	}
	// Everything, also by the ID behind a username.
	for _, who := range []string{"kazw", "sub-kazw"} {
		resp := eval(200, "kazw", `{"principal": "`+who+`"}`)
		if len(resp.GetDecisions()) != len(policy.KnownCapabilities) || resp.GetPermission() != "" {
			t.Fatalf("eval = %v", resp)
		}
		for _, d := range resp.GetDecisions() {
			// Nor does "*" create repositories for people without a team.
			explicit := d.GetPermission() == "combine:repo:create" || d.GetPermission() == "combine:bundle:act-for-user" || d.GetPermission() == "combine:bundle:upload-for-owner" ||
				strings.HasPrefix(d.GetPermission(), "combine:delegate:") || strings.HasPrefix(d.GetPermission(), "combine:revision_transfer:")
			if d.GetPrincipal() != who || d.GetAllowed() == explicit {
				t.Errorf("decision = %v", d)
			}
		}
	}

	// Only policy:admin learns who the bootstrap admins are.
	const admins = `{"permission": "policy:admin"}`
	if got := evalNames(eval(200, "bot", admins)); got != "kazw" {
		t.Errorf("admins for policy:read = %q", got)
	}
	resp := eval(200, "kazw", admins)
	if got := evalNames(resp); got != "kazw root" || resp.GetTotal() != 2 || resp.NextPageToken != nil {
		t.Errorf("admins for policy:admin = %v", resp)
	}
	if k := resp.GetDecisions()[1].GetSources()[0].GetKind(); k != "bootstrap" {
		t.Errorf("source of root = %q", k)
	}
	if resp := eval(200, "bot", `{"permission": "bundle:act-for-user"}`); resp.Total == nil || resp.GetTotal() != 0 {
		t.Errorf("nobody = %v", resp)
	}

	// A draft counts instead of the policy, and has no revision.
	draft, err := json.Marshal(`{"combine": [{"repo": "x", "principals": ["zed"], "capabilities": ["repo:read"]}]} // draft`)
	if err != nil {
		t.Fatal(err)
	}
	resp = eval(200, "bot", `{"permission": "repo:read", "anywhere": true, "draft": {"hujson": `+string(draft)+`}}`)
	if evalNames(resp) != "zed" || resp.Revision != nil {
		t.Errorf("draft = %v", resp)
	}
}

// TestSharedPolicyAPI_EvalPages lists who may do something among 3,000 people
// and agents.
func TestSharedPolicyAPI_EvalPages(t *testing.T) {
	const people, agents = 1500, 1500
	ctx := context.Background()
	st := openTestStore(t)
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true}, log.Default())
	eval := evalCaller(t, call)

	// A third of the people through a group, a third through a team, the agents by wildcard.
	groups := map[string][]string{}
	team := domain.Team{ID: "t1", Slug: "eng"}
	err := st.Transaction(ctx, func(tx domain.Store) error {
		for i := range people {
			id, name := fmt.Sprintf("sub-%04d", i), fmt.Sprintf("person-%04d", i)
			if _, err := tx.UpsertIdentity(ctx, id, name, name, domain.IdentityTypeUser); err != nil {
				return err
			}
			switch i % 3 {
			case 0:
				g := fmt.Sprintf("g%d", i%50)
				groups[g] = append(groups[g], name)
			case 1:
				team.Members = append(team.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: id}, Username: name})
			}
		}
		for i := range agents {
			name := fmt.Sprintf("worker-%04d", i)
			if _, err := tx.UpsertIdentity(ctx, name, name, name, domain.IdentityTypeAgent); err != nil {
				return err
			}
		}
		// Names that look like something else are shown by ID.
		if _, err := tx.UpsertIdentity(ctx, "sub-star", "*", "", domain.IdentityTypeUser); err != nil {
			return err
		}
		return tx.ReplacePolicyBundles(ctx, `{"version": "v1", "max_age": "900s", "bundles": [{"name": "writer", "grants": [{"permission": "*:repo:write"}]}],
			"assignments": [{"id": "eng", "bundle": "writer", "principals": ["team:eng", "sub-star"]}]}`, time.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceTeamDirectory(ctx, "e", []domain.Team{team}, time.Now()); err != nil {
		t.Fatal(err)
	}
	rules := []map[string]any{{"repo": "flow*", "principals": []string{"worker-*"}, "capabilities": []string{"repo:write"}}}
	for g := range groups {
		rules = append(rules, map[string]any{"repo": "*", "principals": []string{"group:" + g}, "capabilities": []string{"repo:write"}})
	}
	doc, err := json.Marshal(map[string]any{"groups": groups, "combine": rules})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := call("root", "PUT", "/policy", string(doc)); code != 200 {
		t.Fatalf("PUT = %d: %s", code, body)
	}

	const query = `"permission": "repo:write", "resource": {"repo": "flow", "branch": "master"}`
	const want = 500 + 500 + agents + 3 // and sub-star, root and worker-* itself
	var names []string
	var slowest time.Duration
	token := ""
	for pages := 1; ; pages++ {
		began := time.Now()
		resp := eval(200, "root", `{`+query+`, "limit": 200, "page_token": "`+token+`"}`)
		slowest = max(slowest, time.Since(began))
		if resp.GetTotal() != want {
			t.Fatalf("total = %d, want %d", resp.GetTotal(), want)
		}
		for _, d := range resp.GetDecisions() {
			names = append(names, d.GetPrincipal())
			if !d.GetAllowed() || len(d.GetSources()) == 0 {
				t.Errorf("decision = %v", d)
			}
		}
		if resp.NextPageToken == nil {
			if pages != (want+199)/200 {
				t.Errorf("%d pages", pages)
			}
			break
		}
		if len(resp.GetDecisions()) != 200 {
			t.Fatalf("page of %d", len(resp.GetDecisions()))
		}
		token = resp.GetNextPageToken()
	}
	if len(names) != want || !slices.IsSorted(names) || len(slices.Compact(slices.Clone(names))) != want || slices.Contains(names, "*") || !slices.Contains(names, "sub-star") {
		t.Errorf("%d names, starting with %q", len(names), names[:5])
	}
	t.Logf("slowest page: %s", slowest)
	if slowest > 3*time.Second { // far above the usual time, for slow machines
		t.Errorf("a page took %s", slowest)
	}

	first := eval(200, "root", `{`+query+`, "principal_query": "SON-000"}`)
	if got := evalNames(first); got != "person-0000 person-0001 person-0003 person-0004 person-0006 person-0007 person-0009" || first.GetTotal() != 7 {
		t.Errorf("query = %q of %d", got, first.GetTotal())
	}
	if n := len(eval(200, "root", `{`+query+`}`).GetDecisions()); n != 50 {
		t.Errorf("default page = %d", n)
	}
	if n := len(eval(200, "root", `{`+query+`, "limit": 100000}`).GetDecisions()); n != 200 {
		t.Errorf("largest page = %d", n)
	}

	// A token is for one query, one version of the bundles and one revision.
	eval(400, "root", `{`+query+`, "principal_query": "x", "page_token": "`+token+`"}`)
	eval(200, "root", `{`+query+`, "limit": 1, "page_token": "`+token+`"}`)
	if err := st.ReplacePolicyBundles(ctx, `{"version": "v2", "max_age": "900s"}`, time.Now()); err != nil {
		t.Fatal(err)
	}
	eval(409, "root", `{`+query+`, "page_token": "`+token+`"}`)
	token = eval(200, "root", `{`+query+`}`).GetNextPageToken()
	if code, body := call("root", "PUT", "/policy/groups/g0/members/new", ""); code != 200 {
		t.Fatalf("add member = %d: %s", code, body)
	}
	eval(409, "root", `{`+query+`, "page_token": "`+token+`"}`)
}
