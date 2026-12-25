package policy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Principals that a privileged rule or assignment names directly are as
// protected as the members of a protected group.
func TestCheckDelegated_DirectPrincipals(t *testing.T) {
	old := mustParse(t, `{
		"groups": {"bots": ["bot", "infra-b"], "plain": []},
		"combine": [
			{"repo": "*", "principals": ["infra-a", "infra-b", "ops-*"], "capabilities": ["policy:onboard"]},
			{"repo": "a", "principals": ["forge"], "capabilities": ["repo:forge_admin"]},
			{"repo": "*", "principals": ["*"], "capabilities": ["agent-key:manage"]},
			{"repo": "a", "principals": ["infra-b"], "capabilities": ["repo:read"]},
			{"repo": "a", "principals": ["bot"], "capabilities": ["repo:read"]},
		],
		"bundle_assignments": [
			{"bundle": "admins", "principals": ["ann", "root-*"]},
			{"bundle": "reader", "principals": ["rita"]},
		],
	}`).WithBundles(bundlesAged(0))
	rule := func(principal string) func(*Policy) {
		return func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Repo: "*", Principals: []string{principal}, Capabilities: []string{"repo:admin", "repo:write", "pr:merge"}})
		}
	}
	member := func(name string) func(*Policy) {
		return func(p *Policy) { p.Groups["plain"] = []string{name} }
	}
	assign := func(principal string) func(*Policy) {
		return func(p *Policy) {
			p.BundleAssignments = append(p.BundleAssignments, BundleAssignment{Bundle: "reader", Principals: []string{principal}})
		}
	}
	check := func(name string, change func(*Policy), ok bool) {
		t.Helper()
		next := old.Clone().WithBundles(old.bundles)
		change(next)
		if err := CheckDelegated(t.Context(), nil, old, next, Caller{Subject: "infra-a", Username: "infra-a"}); (err == nil) != ok || err != nil && !errors.Is(err, ErrProtected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for who, ok := range map[string]bool{
		"infra-b": false, // policy:onboard
		"forge":   false, // repo:forge_admin on one repository
		"ops-1":   false, // by wildcard
		"ann":     false, // privileged bundle
		"root-1":  false, // privileged bundle by wildcard
		"bot":     true,
		"infra-c": true,
		"ops":     true, // not covered by ops-*
		"rita":    true, // ordinary bundle
	} {
		check("rule for "+who, rule(who), ok)
		check("membership of "+who, member(who), ok)
		check("bundle for "+who, assign(who), ok)
	}
	check("take a peer out of a group", func(p *Policy) { p.Groups["bots"] = []string{"bot"} }, false)
	check("remove a peer's ordinary rule", func(p *Policy) { p.Combine = append(p.Combine[:3], p.Combine[4:]...) }, false)
	check("remove an ordinary rule", func(p *Policy) { p.Combine = p.Combine[:4] }, true)
}

// identities is an IdentityLookup of usernames by ID.
type identities map[string]string

func (l identities) GetIdentityByID(_ context.Context, id string) (*domain.Identity, error) {
	if name, ok := l[id]; ok {
		return &domain.Identity{ID: id, Username: name}, nil
	}
	return nil, domain.ErrIdentityNotFound
}

func (l identities) GetIdentityByUsername(_ context.Context, username string) (*domain.Identity, error) {
	for id, name := range l {
		if name == username {
			return &domain.Identity{ID: id, Username: name}, nil
		}
	}
	return nil, domain.ErrIdentityNotFound
}

type brokenLookup struct{ identities }

var errLookup = errors.New("database is down")

func (brokenLookup) GetIdentityByUsername(context.Context, string) (*domain.Identity, error) {
	return nil, errLookup
}

// A delegated admin changes nothing that applies to an admin: neither other
// members of a group with one, nor rules or assignments for such a group or team.
func TestCheckDelegated_AppliesToAdmin(t *testing.T) {
	member := func(id, username string) domain.TeamMember {
		return domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: id}, Username: username}
	}
	teams := NewTeams(true, domain.TeamDirectory{Teams: []domain.Team{
		{Slug: "infra", Members: []domain.TeamMember{member("sub-tim", "tim")}},
		{Slug: "with-tim", Members: []domain.TeamMember{member("sub-tim", "tim"), member("sub-x", "x")}},
		{Slug: "with-ann", Members: []domain.TeamMember{member("sub-ann", "")}},
		{Slug: "with-caller", Members: []domain.TeamMember{member("me", "")}},
		{Slug: "with-op", Members: []domain.TeamMember{member("sub-op", "op-7")}},
		{Slug: "devs", Members: []domain.TeamMember{member("sub-x", "x")}},
	}}, domain.TeamSyncSettings{})
	store := identities{"sub-ann": "ann", "sub-bea": "bea", "sub-gus": "gus", "sub-tim": "tim", "sub-op": "op-7", "sub-root": "root", "sub-x": "x", "sub-lead": "lead", "sub-me": "my-name"}

	old := mustParse(t, `{
		"groups": {
			"mine": ["me", "x"], "mine-by-wildcard": ["m*", "x"], "mine-by-name": ["my-name", "x"], "sso-mine": ["x"],
			"peers": ["gus"], "with-ann": ["ann", "x"], "with-ann-id": ["sub-ann", "x"], "with-bea": ["bea", "x"],
			"with-gus": ["gus", "x"], "with-gus-id": ["sub-gus", "x"], "with-tim": ["sub-tim", "x"], "with-op": ["op-1", "x"],
			"with-op-id": ["sub-op", "x"], "covers-ann": ["an*", "x"], "overlaps-op": ["op-1*", "x"], "over-op": ["o*", "x"],
			"with-root": ["root", "x"], "with-root-id": ["sub-root", "x"], "with-key": ["keys", "x"], "with-boss": ["boss", "x"], "with-owner": ["owner", "x"],
			"with-lead": ["lead", "x"], "with-star": ["*", "x"], "ci": ["ci-*", "x"], "plain": ["x"], "spaced ": ["ann", "x"],
		},
		"combine": [
			{"repo": "*", "principals": ["me"], "capabilities": ["policy:onboard"]},
			{"repo": "*", "principals": ["ann", "sub-bea", "group:peers", "team:infra", "op-*", "group:sso-admins"], "capabilities": ["policy:admin"]},
			{"repo": "*", "principals": ["keys"], "capabilities": ["agent-key:manage"]},
			{"repo": "a", "principals": ["lead"], "capabilities": ["repo:forge_admin"]},
		],
	}`).WithBundles(bundlesAged(0)).WithTeams(teams).WithBootstrap(Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"owner"}})
	caller := Caller{Subject: "me", Username: "me", Groups: []string{"sso-mine", "sso-only"}, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "me"}}

	check := func(name string, store IdentityLookup, from *Policy, change func(*Policy), ok bool) {
		t.Helper()
		next := from.Clone().WithBundles(from.bundles)
		change(next)
		if err := CheckDelegated(t.Context(), store, from, next, caller); (err == nil) != ok || err != nil && !errors.Is(err, ErrProtected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	addRule := func(principal string) func(*Policy) {
		return func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Repo: "a", Principals: []string{principal}, Capabilities: []string{"repo:read"}})
		}
	}
	addAssignment := func(principal string) func(*Policy) {
		return func(p *Policy) {
			p.BundleAssignments = append(p.BundleAssignments, BundleAssignment{Bundle: "reader", Principals: []string{principal}})
		}
	}
	rules := func(principal string, ok bool) {
		t.Helper()
		check("rule for "+principal, store, old, addRule(principal), ok)
		check("assignment for "+principal, store, old, addAssignment(principal), ok)
		// Removing them is checked the same way.
		with := old.Clone()
		addRule(principal)(with)
		with = with.WithBundles(old.bundles).WithTeams(teams).WithBootstrap(old.bootstrap)
		check("remove rule for "+principal, store, with, func(p *Policy) { p.Combine = p.Combine[:len(old.Combine)] }, ok)
	}

	for group, ok := range map[string]bool{
		"mine": false, "mine-by-wildcard": false, "sso-mine": false,
		"with-ann": false, "with-ann-id": false, "with-bea": false, "with-gus": false, "with-gus-id": false,
		"with-tim": false, "with-op": false, "with-op-id": false, "covers-ann": false, "overlaps-op": false, "over-op": false,
		"with-root": false, "with-root-id": false, "with-key": false, "with-boss": false, "with-owner": false, "spaced ": false,
		// The holder of repo:forge_admin is protected, but no admin.
		"with-lead": true,
		"with-star": true, "ci": true, "plain": true, "mine-by-name": true,
	} {
		check("add another member to "+group, store, old, func(p *Policy) { p.Groups[group] = append(p.Groups[group], "y") }, ok)
		check("remove another member from "+group, store, old, func(p *Policy) {
			p.Groups[group] = slices.DeleteFunc(p.Groups[group], func(m string) bool { return m == "x" })
		}, ok)
		rules("group:"+group, ok)
	}
	for _, group := range []string{"mine", "with-ann", "with-gus-id", "mine-by-wildcard"} {
		check("delete "+group, store, old, func(p *Policy) { delete(p.Groups, group) }, false)
	}
	check("delete plain", store, old, func(p *Policy) { delete(p.Groups, "plain") }, true)

	for principal, ok := range map[string]bool{
		"group:sso-admins": false, "group:sso-only": false, "group:sso-other": true,
		"team:infra": false, "team:with-tim": false, "team:with-ann": false, "team:with-caller": false, "team:with-op": false, "team:devs": true,
		"ann": false, "sub-ann": false, "bea": false, "sub-bea": false, "gus": false, "sub-gus": false, "tim": false, "sub-tim": false,
		"op-7": false, "sub-op": false, "root": false, "sub-root": false, "lead": false, "sub-lead": false,
		"x": true, "sub-x": true, "nobody": true,
	} {
		rules(principal, ok)
	}

	// Without a store, names are compared as written.
	check("ID of an admin, no store", nil, old, addRule("sub-ann"), true)
	check("username of an admin, no store", nil, old, addRule("bea"), true)

	next := old.Clone().WithBundles(old.bundles)
	addRule("x")(next)
	if err := CheckDelegated(t.Context(), brokenLookup{store}, old, next, caller); !errors.Is(err, errLookup) {
		t.Errorf("failed lookup: %v", err)
	}
}

// Outside groups, rules and assignments, a delegated admin only adds tests and
// changes comments.
func TestCheckDelegated_RestOfDocument(t *testing.T) {
	const doc = `{
		// a comment
		"hive": {"x": [1, 2]}, "nexus": 1,
		"groups": {"g": []},
		"tests": [
			{"name": "a", "principal": "ann", "allow": ["repo:read"]},
			{"name": "b", "principal": "bob", "resource": {"repo": "r"}, "deny": ["repo:read"]},
		],
	}`
	const a, b = `{"name": "a", "principal": "ann", "allow": ["repo:read"]}`, `{"name": "b", "principal": "bob", "resource": {"repo": "r"}, "deny": ["repo:read"]}`
	tests := func(list string) string { return `{"hive": {"x": [1, 2]}, "nexus": 1, "tests": [` + list + `]}` }
	rest := func(keys string) string { return `{"tests": [` + a + `,` + b + `]` + keys + `}` }
	for name, c := range map[string]struct {
		next string
		ok   bool
	}{
		"nothing but comments":  {tests(a + "," + b), true},
		"reordered tests":       {tests(b + "," + a), true},
		"added test":            {tests(a + `, {"principal": "eve", "deny": ["repo:read"]}, ` + b), true},
		"removed test":          {tests(a), false},
		"no tests":              {`{"hive": {"x": [1, 2]}, "nexus": 1}`, false},
		"changed test":          {tests(a + "," + strings.Replace(b, "deny", "allow", 1)), false},
		"renamed test":          {tests(a + "," + strings.Replace(b, `"b"`, `"c"`, 1)), false},
		"one test twice":        {tests(a + "," + a), false},
		"reordered keys":        {rest(`, "nexus": 1, /* new */ "hive": {"x": [1, 2],}`), true},
		"changed key":           {rest(`, "nexus": 1, "hive": {"x": [1, 3]}`), false},
		"removed key":           {rest(`, "nexus": 1`), false},
		"added key":             {rest(`, "nexus": 1, "hive": {"x": [1, 2]}, "flow": {}`), false},
		"key in other spelling": {rest(`, "nexus": 1, "hive": {"x": [1, 2]}, "Groups": {}`), false},
		"repeated key":          {rest(`, "nexus": 2, "nexus": 1, "hive": {"x": [1, 2]}`), false},
	} {
		next := strings.Replace(c.next, "{", `{"groups": {"g": ["new"]}, `, 1)
		if err := CheckDelegated(t.Context(), nil, mustParse(t, doc), mustParse(t, next), Caller{Subject: "me"}); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrProtected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := CheckDelegated(t.Context(), nil, mustParse(t, `{"tests": {"broken": 1}}`), mustParse(t, `{}`), Caller{Subject: "me"}); !errors.Is(err, ErrProtected) {
		t.Errorf("tests that cannot be read: %v", err)
	}
}
