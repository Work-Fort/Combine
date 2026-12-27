package policy_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// fakeLeads is Hive's answer about Leads.
type fakeLeads struct {
	teams []domain.Team
	err   error
	asked int
}

func (f *fakeLeads) CurrentProjectLeads(context.Context) (domain.ProjectLeads, error) {
	f.asked++
	return domain.NewProjectLeads(f.teams), f.err
}

func leading(tm domain.Team, project string, agents ...string) domain.Team {
	tm.Projects = append(slices.Clone(tm.Projects), domain.TeamProject{ID: project, Name: "label", LeadAgentIDs: agents})
	return tm
}

const leadRule = `{"id": "project-lead-access", "principals": ["*"], "grants": [{"permission": "combine:pr:merge", "scope": {"repo": "self:lead"}}]}`

func newLeadWorld(t *testing.T, doc string) (*projectWorld, *fakeLeads) {
	w, f := newProjectWorld(t, doc), &fakeLeads{}
	w.Provider = policy.NewProvider(w.st, nil, policy.Bootstrap{HiveTeams: true, Git: git.NewRepositories(w.dir), SuperAdmins: []string{"sub-boss"}, Leads: f})
	w.repo("app", "prj_1", "main")
	w.repo("sib", "prj_2", "main")
	w.repo("free", "", "main")
	return w, f
}

func decision(p *policy.Policy, id domain.Caller, capability, repo string) string {
	ok, err := p.Decide(policy.CallerOf(id), capability, repo, "main")
	switch {
	case errors.Is(err, domain.ErrProjectLeadsUnavailable) && !ok:
		return "unknown"
	case err != nil:
		return "wrong error: " + err.Error()
	case ok:
		return "yes"
	}
	return "no"
}

func TestLeadGrant(t *testing.T) {
	w, hive := newLeadWorld(t, `{"combine": [`+leadRule+`]}`)
	eng := team("eng", agent("lead"), agent("sibling"), agent("member"), person("sub-alice"))
	eng = leading(leading(eng, "prj_1", "lead", "sub-alice"), "prj_2", "sibling")
	// The synced copy says that everyone leads prj_1. It must not matter.
	w.teams(time.Minute, leading(eng, "prj_1", "lead", "sibling", "member", "removed"))
	check := func(when string, id domain.Caller, repo, want string) {
		t.Helper()
		if got := decision(w.policy(), id, "pr:merge", repo); got != want {
			t.Errorf("%s: %s merges in %s: %s, want %s", when, id.Subject, repo, got, want)
		}
	}
	hive.teams = []domain.Team{eng}
	check("Lead", mtls("lead"), "app", "yes")
	check("Lead", mtls("lead"), "sib", "no")
	check("sibling Lead", mtls("sibling"), "app", "no")
	check("removed Lead", mtls("removed"), "app", "no")
	if got := w.rights(mtls("lead"), "app"); got != "merge" {
		t.Errorf("a Lead may %q, want only to merge", got)
	}
	asked := hive.asked
	check("no project", mtls("lead"), "free", "no")
	check("no repository", mtls("lead"), "missing", "no")
	check("person with the ID of a Lead", oidc("lead", "lead"), "app", "no")
	check("person listed as a Lead", oidc("sub-alice", "alice"), "app", "no")
	unproven := mtls("lead")
	unproven.Principal = domain.Principal{}
	check("no proof", unproven, "app", "no")
	scoped := mtls("lead")
	scoped.Scopes = []string{"repo:read"}
	check("scoped credential", scoped, "app", "no")
	if w.policy().AllowsOwner(agent("lead"), "pr:merge", "app") {
		t.Error("an owner that a service names counts as a Lead")
	}
	if hive.asked != asked {
		t.Errorf("asked Hive %d times about callers who can't be Leads", hive.asked-asked)
	}

	hive.teams = []domain.Team{leading(team("eng", agent("lead")), "prj_1", "lead"), leading(team("ops", agent("lead")), "prj_1", "lead")}
	check("project of two teams", mtls("lead"), "app", "no")
	hive.teams = []domain.Team{team("eng", agent("lead")), leading(team("ops"), "prj_1")}
	check("project moved", mtls("lead"), "app", "no")
	hive.teams = []domain.Team{leading(team("eng", agent("member")), "prj_1", "lead"), team("ops", agent("lead"))}
	check("listed, but not in the team", mtls("lead"), "app", "no")

	hive.err = domain.ErrProjectLeadsUnavailable
	check("Hive down", mtls("lead"), "app", "unknown")
	check("Hive down", mtls("member"), "app", "unknown")
	check("Hive down, no project", mtls("lead"), "free", "no")
	check("Hive down, scoped credential", scoped, "app", "no")
	if w.policy().Allows(policy.CallerOf(mtls("lead")), "pr:merge", "app", "main") {
		t.Error("allowed while Hive is down")
	}
	if ok, err := w.policy().Decide(policy.CallerOf(mtls("lead")), "repo:read", "app", ""); ok || err != nil {
		t.Errorf("a right that no Lead rule gives = %t, %v", ok, err)
	}
}

// A broader grant decides without Hive. The policy has no deny rules, so nothing
// that Hive could say would take it away.
func TestLeadGrantUnknownWithBroaderGrant(t *testing.T) {
	w, hive := newLeadWorld(t, `{"combine": [`+leadRule+`,
		{"repo": "app", "principals": ["service"], "capabilities": ["pr:merge"]},
		{"repo": "self:lead", "principals": ["*"], "capabilities": ["repo:write"], "branches": ["main"]}]}`)
	hive.err = errors.New("down")
	if got := decision(w.policy(), mtls("service"), "pr:merge", "app"); got != "yes" || hive.asked != 0 {
		t.Errorf("broader grant: %s, asked Hive %d times", got, hive.asked)
	}
	// What the credential can't do stays refused.
	scoped := mtls("service")
	scoped.Scopes = []string{"repo:read"}
	if got := decision(w.policy(), scoped, "pr:merge", "app"); got != "no" {
		t.Errorf("scoped credential: %s", got)
	}
	for ref, want := range map[string]error{"refs/heads/main": domain.ErrProjectLeadsUnavailable, "refs/heads/x": nil, "refs/tags/v1": nil} {
		if ok, err := w.policy().DecideRef(policy.CallerOf(mtls("lead")), "app", ref); ok || !errors.Is(err, want) {
			t.Errorf("push %s = %t, %v, want %v", ref, ok, err, want)
		}
	}
	// Without a Hive nobody is a Lead.
	none := policy.NewProvider(w.st, nil, policy.Bootstrap{Git: git.NewRepositories(w.dir)})
	if got := decision(none.Snapshot(t.Context()).Policy, mtls("lead"), "pr:merge", "app"); got != "no" {
		t.Errorf("without a Hive: %s", got)
	}
}

func TestLeadScopeInBundles(t *testing.T) {
	w, hive := newLeadWorld(t, `{"bundle_assignments": [
		{"bundle": "merger", "principals": ["lead", "sibling"], "scope": {"repo": "self:lead"}},
		{"bundle": "lead-merger", "principals": ["other"], "scope": {"repo": "self"}}]}`)
	eng := team("eng", agent("lead"), agent("sibling"), agent("other"))
	eng = leading(leading(eng, "prj_1", "lead", "other"), "prj_2", "sibling")
	w.teams(time.Minute, eng)
	hive.teams = []domain.Team{eng}
	if err := w.st.ReplacePolicyBundles(t.Context(), `{"version":"1","max_age":"3600s","bundles":[
		{"name":"merger","grants":[{"permission":"combine:pr:merge"}]},
		{"name":"lead-merger","grants":[{"permission":"combine:pr:merge","scope":{"repo":"self:lead"}}]}]}`, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.Invalidate()
	check := func(who, want string) {
		t.Helper()
		if got := decision(w.policy(), mtls(who), "pr:merge", "app"); got != want {
			t.Errorf("%s: %s, want %s", who, got, want)
		}
	}
	check("lead", "yes")
	check("sibling", "no")
	check("other", "yes")
	hive.err = errors.New("down")
	check("lead", "unknown")
	check("nobody", "no")
	if d := w.policy().BundleGrants(policy.CallerOf(mtls("lead")), "pr:merge", "app", ""); len(d.Sources) > 0 || !d.Unknown {
		t.Errorf("BundleGrants = %+v", d)
	}
}

func TestEvalLeads(t *testing.T) {
	w, hive := newLeadWorld(t, `{"combine": [`+leadRule+`]}`)
	eng := team("eng", agent("lead"), agent("member"))
	eng = leading(eng, "prj_1", "lead")
	w.teams(time.Minute, eng)
	hive.teams = []domain.Team{eng}
	eval := func(anywhere bool) *policy.Evaluator {
		t.Helper()
		snap := w.Snapshot(t.Context())
		people, err := principal.People(t.Context(), w.st, snap.Policy, snap.Teams)
		if err != nil {
			t.Fatal(err)
		}
		return policy.NewEvaluator(snap.Policy, people, map[string]string{"repo": "app"}, anywhere)
	}
	for _, anywhere := range []bool{false, true} {
		hive.asked = 0
		var names []string
		for _, d := range eval(anywhere).WhoMay("pr:merge", "") {
			names = append(names, d.GetPrincipal())
		}
		if !slices.Equal(names, []string{"lead", "sub-boss"}) || hive.asked != 1 {
			t.Errorf("anywhere %t: who may merge = %q, asked Hive %d times", anywhere, names, hive.asked)
		}
		if d := eval(anywhere).May("member", "pr:merge"); d.GetAllowed() || d.GetDeniedReason() != "no_grant" {
			t.Errorf("anywhere %t: member: %v", anywhere, d)
		}
	}
	hive.err = errors.New("down")
	if d := eval(false).May("lead", "pr:merge"); d.GetAllowed() || d.GetDeniedReason() != "team_membership_unknown" {
		t.Errorf("Hive down: %v", d)
	}
}

// The documented rule is valid, but only an example.
func TestLeadExample(t *testing.T) {
	template := teamAccessTemplate(t)
	if !strings.Contains(template, `{"permission": "combine:pr:merge", "scope": {"repo": "self:lead"}}`) {
		t.Error("the template doesn't show the rule for Leads")
	}
	for r := range slices.Values(mustParse(t, template).Combine) {
		for _, g := range r.Grants {
			if g.Scope["repo"] == "self:lead" {
				t.Error("the rule for Leads is on without being asked for")
			}
		}
	}
	p := mustParse(t, `{"combine": [`+leadRule+`]}`)
	if !p.NeedsHive() {
		t.Error("the rule doesn't depend on Hive")
	}
	if w := p.WithTeams(teamsAged(time.Minute)).Warnings(); len(w) > 0 {
		t.Errorf("warnings: %q", w)
	}
}

// A right for Leads is for some of the team, not for everyone whom "*" matches.
func TestLeadGrantInAudience(t *testing.T) {
	w, hive := newLeadWorld(t, `{"combine": [`+leadRule+`,
		{"principals": ["*"], "grants": [{"permission": "combine:repo:read", "scope": {"repo": "self"}}]}]}`)
	eng := leading(team("eng", agent("lead"), agent("member")), "prj_1", "lead")
	w.teams(time.Minute, eng, team("ops", agent("outsider")))
	hive.teams = []domain.Team{eng}
	audience := func(project string) *policy.RepoAudience {
		return w.policy().Planned("new", "tm_eng", project, nil).Audience(policy.NewPeople(nil, nil), "new", "tm_eng")
	}
	a := audience("prj_1")
	something, files := a.Everyone()
	others, open := a.Others()
	if something || files || others != (domain.AudienceCount{People: 1}) || open { // the super admin
		t.Errorf("everyone = %t, %t, others = %+v, %t", something, files, others, open)
	}
	if !a.WholeTeam() || a.Team() != (domain.AudienceCount{Agents: 2}) {
		t.Errorf("team = %+v", a.Team())
	}
	// A new project has no Leads, so what the Lead may do makes the difference.
	if a.Digest("x") == audience("").Digest("x") {
		t.Error("the digest doesn't show that a Lead may merge")
	}
}

// Leading another project gives nothing on a project that doesn't exist yet.
func TestLeadGrantForNewProject(t *testing.T) {
	w, hive := newLeadWorld(t, `{"combine": [{"principals": ["*"], "grants": [{"permission": "combine:repo:create", "scope": {"repo": "self:lead"}}]}]}`)
	eng := leading(team("eng", agent("lead")), "prj_1", "lead")
	w.teams(time.Minute, eng, team("ops"))
	hive.teams = []domain.Team{eng}
	lead := policy.CallerOf(mtls("lead"))
	if !w.policy().MayCreateIn(lead, "new", "tm_eng", "prj_1") {
		t.Error("a Lead can't create a repository for the project")
	}
	for _, id := range []string{"tm_eng", "tm_ops"} {
		if w.policy().MayCreateIn(lead, "new", id, "") {
			t.Errorf("a Lead creates a repository for a new project of %s", id)
		}
	}
}
