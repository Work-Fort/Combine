package policy_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

const sharedDoc = `{
	// Shared with sibling services; their keys are not Combine's.
	"hive": {"anything": true},
	"groups": {
		"admin": ["kazw"],
		"agent-operations": ["ops", "uuid-ops2"],
		"bots": ["bot"],
	},
	"combine": [
		{"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["group:agent-operations"], "capabilities": ["policy:onboard", "repo:read"]},
		{"repo": "work/*", "principals": ["group:bots"], "capabilities": ["repo:read", "repo:write"], "branches": ["feat/*"]},
		{"repo": "work/app", "principals": ["group:oidc-leads", "lead"], "capabilities": ["pr:merge"]},
	],
}`

func mustParse(t *testing.T, doc string) *policy.Policy {
	t.Helper()
	p, err := policy.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return p
}

func TestDatabaseRoundTripParity(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	original := mustParse(t, sharedDoc)
	if _, err := policy.Save(ctx, st, original, 0, "test", ""); err != nil {
		t.Fatal(err)
	}
	snap, err := policy.Resolve(ctx, st, nil, policy.Bootstrap{})
	if err != nil || snap.Source != policy.SourceDatabase || snap.Revision != 1 {
		t.Fatalf("resolve = %+v, %v", snap, err)
	}

	callers := []struct {
		subject, username string
		groups            []string
	}{
		{"s", "kazw", nil},
		{"s", "ops", nil},
		{"uuid-ops2", "other", nil},
		{"s", "bot", nil},
		{"s", "lead", nil},
		{"s", "nobody", nil},
		{"s", "nobody", []string{"oidc-leads"}},
		{"s", "nobody", []string{"admin"}},
		{"", "", nil},
	}
	for _, c := range callers {
		for capability := range policy.KnownCapabilities {
			for _, repo := range []string{"", "work/app", "work/lib", "other"} {
				for _, branch := range []string{"", "main", "feat/x"} {
					want := original.Can(policy.Caller{Subject: c.subject, Username: c.username, Groups: c.groups}, capability, repo, branch)
					got := snap.Policy.Can(policy.Caller{Subject: c.subject, Username: c.username, Groups: c.groups}, capability, repo, branch)
					if got != want {
						t.Errorf("%+v %s %q %q: database=%v file=%v", c, capability, repo, branch, got, want)
					}
				}
			}
		}
	}

	if _, err := policy.Save(ctx, st, original, 0, "test", ""); !errors.Is(err, domain.ErrPolicyConflict) {
		t.Errorf("stale save: got %v, want conflict", err)
	}
}

func TestResolvePrecedence(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	file := func() (*policy.Policy, error) { return mustParse(t, sharedDoc), nil }
	check := func(name string, f func() (*policy.Policy, error), boot []string, want policy.Source) policy.Snapshot {
		t.Helper()
		snap, err := policy.Resolve(ctx, st, f, policy.Bootstrap{Admins: boot})
		if err != nil || snap.Source != want {
			t.Fatalf("%s: source %q, err %v; want %q", name, snap.Source, err, want)
		}
		return snap
	}

	if snap := check("nothing", nil, nil, policy.SourceNone); snap.Policy != nil {
		t.Fatal("legacy mode must have no policy")
	}
	snap := check("bootstrap", nil, []string{"root"}, policy.SourceBootstrap)
	if !snap.Policy.Can(policy.Caller{Username: "root"}, policy.CapPolicyAdmin, "", "") {
		t.Error("bootstrap admin must hold policy:admin on an empty database")
	}
	if snap.Policy.Can(policy.Caller{Username: "kazw"}, "repo:read", "x", "") {
		t.Error("bootstrap-only mode must default deny")
	}
	check("file", file, []string{"root"}, policy.SourceFile)

	if _, err := policy.Save(ctx, st, &policy.Policy{}, 0, "test", ""); err != nil {
		t.Fatal(err)
	}
	snap = check("database over file", file, []string{"root"}, policy.SourceDatabase)
	if snap.Policy.Can(policy.Caller{Username: "kazw"}, "repo:read", "x", "") || !snap.Policy.Can(policy.Caller{Username: "root"}, "repo:read", "x", "") {
		t.Error("database policy must replace the file, keeping bootstrap admins")
	}
}

func TestPolicyCapabilitiesAreGlobal(t *testing.T) {
	for _, doc := range []string{
		`{"combine":[{"repo":"a","principals":["x"],"capabilities":["policy:admin"]}]}`,
		`{"combine":[{"repo":"*","principals":["x"],"capabilities":["policy:onboard"],"branches":["main"]}]}`,
		`{"combine":[{"repo":"a","principals":["x"],"capabilities":["agent-key:manage"]}]}`,
		`{"combine":[{"repo":"*","principals":["x"],"capabilities":["agent-key:manage"],"branches":["main"]}]}`,
	} {
		if _, err := policy.Parse([]byte(doc)); err == nil {
			t.Errorf("expected rejection of %s", doc)
		}
	}
	// A scoped "*" rule grants nothing over the policy itself.
	p := mustParse(t, `{"combine":[
		{"repo":"*","principals":["x"],"capabilities":["*"],"branches":["feat/*"]},
		{"repo":"a","principals":["y"],"capabilities":["*"]}]}`)
	for _, user := range []string{"x", "y"} {
		for _, c := range []string{policy.CapPolicyAdmin, policy.CapAgentKeyManage} {
			if p.Can(policy.Caller{Username: user}, c, "", "") {
				t.Errorf("%s must not hold %s", user, c)
			}
		}
	}
}

func TestCheckDelegated(t *testing.T) {
	old := mustParse(t, sharedDoc).WithBootstrap(policy.Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"owner"}})
	ops := policy.Caller{Subject: "uuid-ops", Username: "ops"}
	rule := func(principal string, caps ...string) policy.Rule {
		return policy.Rule{Repo: "work/*", Principals: []string{principal}, Capabilities: caps}
	}
	add := func(r policy.Rule) func(*policy.Policy) {
		return func(p *policy.Policy) { p.Combine = append(p.Combine, r) }
	}
	member := func(group string, members ...string) func(*policy.Policy) {
		return func(p *policy.Policy) { p.Groups[group] = append(p.Groups[group], members...) }
	}

	allowed := map[string]func(*policy.Policy){
		"onboard agent":           member("bots", "new-agent"),
		"offboard agent":          member("bots"),
		"create group":            member("new-team", "new-agent"),
		"delete non-protected":    func(p *policy.Policy) { delete(p.Groups, "bots") },
		"grant agent repo rights": add(rule("new-agent", "repo:read", "pr:write", "key:manage")),
		"grant group repo rights": add(rule("group:bots", "webhook:admin")),
		"remove non-privileged":   func(p *policy.Policy) { p.Combine = slices.Delete(p.Combine, 2, 3) },
		"reorder is not a change": func(p *policy.Policy) { p.Combine[0], p.Combine[3] = p.Combine[3], p.Combine[0] },
	}
	denied := map[string]func(*policy.Policy){
		"join admin":                member("admin", "new-agent"),
		"empty admin":               func(p *policy.Policy) { p.Groups["admin"] = nil },
		"delete admin":              func(p *policy.Policy) { delete(p.Groups, "admin") },
		"join onboard group":        member("agent-operations", "new-agent"),
		"leave onboard group":       func(p *policy.Policy) { p.Groups["agent-operations"] = nil },
		"add self to a group":       member("bots", "ops"),
		"add self by subject":       member("new-team", "uuid-ops"),
		"add bootstrap to group":    member("bots", "root"),
		"add super-admin to group":  member("bots", "kazw"),
		"add admin peer to group":   member("new-team", "uuid-ops2"),
		"join super_admin":          member("super_admin", "new-agent"),
		"create super_admin":        func(p *policy.Policy) { p.Groups["super_admin"] = []string{} },
		"add bootstrap super admin": member("bots", "owner"),
		"rule for super_admin":      add(rule("group:super_admin", "repo:read")),
		"grant star":                add(rule("new-agent", "*")),
		"grant policy admin":        add(policy.Rule{Repo: "*", Principals: []string{"new-agent"}, Capabilities: []string{policy.CapPolicyAdmin}}),
		"grant policy onboard":      add(policy.Rule{Repo: "*", Principals: []string{"new-agent"}, Capabilities: []string{policy.CapPolicyOnboard}}),
		"grant policy read":         add(policy.Rule{Repo: "*", Principals: []string{"new-agent"}, Capabilities: []string{policy.CapPolicyRead}}),
		"grant agent keys":          add(policy.Rule{Repo: "*", Principals: []string{"new-agent"}, Capabilities: []string{policy.CapAgentKeyManage}}),
		"grant self":                add(rule("ops", "repo:admin")),
		"grant everyone":            add(rule("*", "repo:write")),
		"rule for admin group":      add(rule("group:admin", "repo:read")),
		"rule for own group":        add(rule("group:agent-operations", "repo:admin")),
		"rule for protected member": add(rule("kazw", "repo:read")),
		"rule for bootstrap":        add(rule("root", "repo:read")),
		"remove super-admin rule":   func(p *policy.Policy) { p.Combine = p.Combine[1:] },
		"remove merge rule":         func(p *policy.Policy) { p.Combine = p.Combine[:3] },
		"widen onboard rule":        func(p *policy.Policy) { p.Combine[1].Capabilities = []string{"*"} },
		"mixed allowed and denied": func(p *policy.Policy) {
			p.Groups["bots"] = append(p.Groups["bots"], "a")
			p.Groups["admin"] = append(p.Groups["admin"], "a")
		},
	}

	// A super-admin's memberships in ordinary groups are protected too.
	shared := old.Clone()
	shared.Groups["bots"] = append(shared.Groups["bots"], "kazw")
	sharedOld := shared.WithBootstrap(policy.Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"owner"}})
	for name, change := range map[string]func(*policy.Policy){
		"remove super-admin from group": func(p *policy.Policy) { p.Groups["bots"] = []string{"bot"} },
		"delete group of a super-admin": func(p *policy.Policy) { delete(p.Groups, "bots") },
	} {
		next := sharedOld.Clone()
		change(next)
		if err := policy.CheckDelegated(t.Context(), nil, sharedOld, next, ops); !errors.Is(err, policy.ErrProtected) {
			t.Errorf("%s: got %v, want ErrProtected", name, err)
		}
	}

	for name, change := range allowed {
		next := old.Clone()
		if name == "offboard agent" {
			next.Groups["bots"] = nil
		} else {
			change(next)
		}
		if err := policy.CheckDelegated(t.Context(), nil, old, next, ops); err != nil {
			t.Errorf("%s: unexpected denial: %v", name, err)
		}
	}
	for name, change := range denied {
		next := old.Clone()
		change(next)
		if err := policy.CheckDelegated(t.Context(), nil, old, next, ops); !errors.Is(err, policy.ErrProtected) {
			t.Errorf("%s: got %v, want ErrProtected", name, err)
		}
	}
}

// Holders of agent-key:manage, repo:forge_admin, bundle:upload,
// bundle:read and bundle:promote are as protected as those of policy:admin.
func TestCheckDelegated_AgentKeyManage(t *testing.T) {
	for _, capability := range []string{policy.CapPolicyAdmin, policy.CapAgentKeyManage, policy.CapActForUser, policy.CapBundleUploadForOwner, policy.CapRepoForgeAdmin, policy.CapBundleUpload, policy.CapBundleRead, policy.CapBundlePromote} {
		old := mustParse(t, `{"groups": {"minters": ["flow"], "other": []}, "combine": [
			{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]},
			{"repo": "*", "principals": ["group:minters", "team:core"], "capabilities": ["`+capability+`"]}]}`).
			WithTeams(policy.NewTeams(true, domain.TeamDirectory{Teams: []domain.Team{
				{Slug: "core", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "cora"}, Username: "cora"}}},
			}}, domain.TeamSyncSettings{}))
		grant := func(principal string) func(*policy.Policy) {
			return func(p *policy.Policy) {
				p.Combine = append(p.Combine, policy.Rule{Repo: "a", Principals: []string{principal}, Capabilities: []string{"repo:read"}})
			}
		}
		for name, change := range map[string]func(*policy.Policy){
			"join the group":       func(p *policy.Policy) { p.Groups["minters"] = append(p.Groups["minters"], "x") },
			"leave the group":      func(p *policy.Policy) { p.Groups["minters"] = nil },
			"drop the rule":        func(p *policy.Policy) { p.Combine = p.Combine[:1] },
			"rule for the group":   grant("group:minters"),
			"rule for the team":    grant("team:core"),
			"rule for a member":    grant("flow"),
			"rule for team member": grant("cora"),
			"regroup a member":     func(p *policy.Policy) { p.Groups["other"] = []string{"flow"} },
		} {
			next := old.Clone()
			change(next)
			if err := policy.CheckDelegated(t.Context(), nil, old, next, policy.Caller{Username: "ops"}); !errors.Is(err, policy.ErrProtected) {
				t.Errorf("%s: %s: got %v, want ErrProtected", capability, name, err)
			}
		}
		for who, want := range map[string]bool{"flow": true, "cora": true, "ops": true, "x": false} {
			if got := old.NamesPrivileged(policy.Caller{Subject: who, Username: who}); got != want {
				t.Errorf("%s: NamesPrivileged(%s) = %t, want %t", capability, who, got, want)
			}
		}
	}
}
