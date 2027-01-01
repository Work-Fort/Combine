package policy_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// projectWorld has repositories with projects, and a policy, in a real store.
type projectWorld struct {
	t   *testing.T
	st  domain.Store
	dir string
	*policy.Provider
	etag int
}

func teamAccessTemplate(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile("../../../docs/policy/team-access.hujson")
	if err != nil {
		t.Fatal(err)
	}
	return string(doc)
}

func newProjectWorld(t *testing.T, doc string) *projectWorld {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w := &projectWorld{t: t, st: st, dir: t.TempDir()}
	w.Provider = policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true, Git: git.NewRepositories(w.dir), SuperAdmins: []string{"sub-boss"}})
	if _, err := policy.Save(t.Context(), st, mustParse(t, doc), 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	return w
}

// repo adds a repository whose default branch is main. Without commits it is empty.
func (w *projectWorld) repo(name, project string, branches ...string) *domain.Repo {
	w.t.Helper()
	repo := &domain.Repo{Name: name, ProjectID: project, ProjectName: "label"}
	if err := w.st.CreateRepo(w.t.Context(), repo); err != nil {
		w.t.Fatal(err)
	}
	path := filepath.Join(w.dir, name+".git")
	git := func(args ...string) string {
		cmd := exec.CommandContext(w.t.Context(), "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			w.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--bare", "-b", "main", path)
	if len(branches) > 0 {
		tree := git("-C", path, "hash-object", "-t", "tree", "-w", "/dev/null")
		commit := git("-C", path, "commit-tree", "-m", "one", tree)
		for _, b := range branches {
			git("-C", path, "update-ref", "refs/heads/"+b, commit)
		}
	}
	return repo
}

func owning(tm domain.Team, projects ...string) domain.Team {
	tm.Projects = []domain.TeamProject{}
	for _, id := range projects {
		tm.Projects = append(tm.Projects, domain.TeamProject{ID: id, Name: "label"})
	}
	return tm
}

// teams replaces Hive's teams, as confirmed age ago.
func (w *projectWorld) teams(age time.Duration, teams ...domain.Team) {
	w.t.Helper()
	w.etag++
	if err := w.st.ReplaceTeamDirectory(w.t.Context(), strings.Repeat("e", w.etag), teams, time.Now().Add(-age)); err != nil {
		w.t.Fatal(err)
	}
	w.Invalidate()
}

func (w *projectWorld) policy() *policy.Policy { return w.Snapshot(context.Background()).Policy }

// rights returns what id may do on a repository, as short names.
func (w *projectWorld) rights(id domain.Caller, repo string) string {
	p, c := w.policy(), policy.CallerOf(id)
	var out []string
	for _, x := range []struct {
		name string
		ok   bool
	}{
		{"read", p.Allows(c, "repo:read", repo, "")},
		{"feat", p.AllowsRef(c, repo, "refs/heads/feat/x")},
		{"main", p.AllowsRef(c, repo, "refs/heads/main")},
		{"tag", p.AllowsRef(c, repo, "refs/tags/v1")},
		{"pr", p.Allows(c, "pr:write", repo, "")},
		{"merge", p.Allows(c, "pr:merge", repo, "")},
		{"admin", p.Allows(c, "repo:admin", repo, "")},
		{"forge", p.Allows(c, "repo:forge_admin", repo, "")},
	} {
		if x.ok {
			out = append(out, x.name)
		}
	}
	return strings.Join(out, " ")
}

func TestTeamAccessTemplate(t *testing.T) {
	const member = "read feat pr"
	w := newProjectWorld(t, teamAccessTemplate(t))
	w.repo("app", "prj_1", "main", "feat/x")
	w.repo("empty", "prj_1")
	w.repo("free", "", "main")
	w.repo("prj_1", "", "main") // named like a project
	w.repo("self", "", "main")
	eng, ops := owning(team("eng", agent("bot"), person("sub-alice")), "prj_1"), owning(team("ops", agent("other")), "prj_2")
	bot, other := mtls("bot"), mtls("other")
	check := func(name string, id domain.Caller, repo, want string) {
		t.Helper()
		if got := w.rights(id, repo); got != want {
			t.Errorf("%s: %s on %s may %q, want %q", name, id.Subject, repo, got, want)
		}
	}

	w.teams(time.Minute, eng, ops)
	check("member", bot, "app", member)
	check("person", oidc("sub-alice", "alice"), "app", member)
	check("member of another team", other, "app", "")
	check("agent named like a person's ID", mtls("sub-alice"), "app", "")
	check("claimed group", oidc("s", "bot", "team:eng", "eng"), "app", "")
	noProof := mtls("bot")
	noProof.Principal = domain.Principal{}
	check("no proof", noProof, "app", "")
	check("anonymous", domain.Caller{}, "app", "")
	for _, repo := range []string{"free", "prj_1", "self", "missing", "", "app.git", "/app", "x/../app"} {
		check("no project", bot, repo, "")
	}
	// The first push decides what the default branch is.
	check("empty repository", bot, "empty", "read pr")

	w.teams(time.Minute, owning(eng), owning(ops, "prj_1"))
	check("project moved away", bot, "app", "")
	check("project moved here", other, "app", member)
	w.teams(time.Minute, owning(eng, "prj_3"), ops)
	check("project deleted", bot, "app", "")
	w.teams(time.Minute, eng, owning(ops, "prj_1"))
	check("listed twice", bot, "app", "")
	check("listed twice", other, "app", "")
	w.teams(25*time.Hour, eng, ops)
	check("stale", bot, "app", "")
	w.teams(-time.Hour, eng, ops)
	check("from the future", bot, "app", "")
	eng.Projects = nil
	w.teams(time.Minute, eng, ops)
	check("copy without projects", bot, "app", "")
}

func TestOwnRepositoryScopes(t *testing.T) {
	w := newProjectWorld(t, `{"groups": {"devs": ["bot", "loner"]}, "combine": [
		{"repo": "self", "principals": ["group:devs"], "capabilities": ["repo:write"], "branches": ["feat/*", "!~DEFAULT_BRANCH"]},
		{"repo": "wip", "principals": ["loner"], "capabilities": ["repo:write"], "branches": ["!~DEFAULT_BRANCH"]},
		{"repo": "[s]elf", "principals": ["loner"], "capabilities": ["repo:read"]}]}`)
	w.repo("app", "prj_1", "main")
	w.repo("wip", "", "main")
	w.repo("self", "", "main")
	w.teams(time.Minute, owning(team("eng", agent("bot"), agent("mate")), "prj_1"))
	for _, c := range []struct{ who, repo, want string }{
		{"bot", "app", "feat"},
		{"loner", "app", ""}, // in the group, not in the team
		{"mate", "app", ""},  // in the team, not in the group
		{"loner", "wip", "feat"},
		{"loner", "self", "read"},
	} {
		if got := w.rights(mtls(c.who), c.repo); got != c.want {
			t.Errorf("%s on %s may %q, want %q", c.who, c.repo, got, c.want)
		}
	}
}

func TestOwnRepositoriesInBundles(t *testing.T) {
	w := newProjectWorld(t, `{"bundle_assignments": [{"bundle": "writer", "principals": ["*"], "scope": {"repo": "self"}}]}`)
	w.repo("app", "prj_1", "main")
	w.teams(time.Minute, owning(team("eng", agent("bot")), "prj_1"), owning(team("ops", agent("other")), "prj_2"))
	if err := w.st.ReplacePolicyBundles(t.Context(), `{"version":"1","max_age":"3600s","bundles":[{"name":"writer","grants":[
		{"permission":"combine:repo:write","scope":{"branch":"!~DEFAULT_BRANCH"}},{"permission":"combine:repo:read"}]}]}`, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.Invalidate()
	if got := w.rights(mtls("bot"), "app"); got != "read feat" {
		t.Errorf("member may %q", got)
	}
	if got := w.rights(mtls("other"), "app"); got != "" {
		t.Errorf("other may %q", got)
	}
	if d := w.policy().BundleGrants(policy.CallerOf(mtls("other")), "repo:read", "app", ""); len(d.Sources) > 0 {
		t.Errorf("BundleGrants for another team = %v", d.Sources)
	}
}

func TestMayCreateForAndSetProject(t *testing.T) {
	w := newProjectWorld(t, `{"combine": [
		{"principals": ["*"], "grants": [{"permission": "combine:repo:create", "scope": {"repo": "self"}}]},
		{"repo": "org/*", "principals": ["named"], "capabilities": ["repo:create"]},
		{"repo": "*", "principals": ["operator", "bot", "service"], "capabilities": ["repo:admin"]},
		{"repo": "*", "principals": ["everything"], "capabilities": ["*"]}]}`)
	w.repo("app", "prj_1", "main")
	scoped := mtls("bot")
	scoped.Scopes = []string{"repo:admin"}
	boss := oidc("sub-boss", "boss")
	eng := owning(team("eng", agent("bot"), agent("mate"), agent("named")), "prj_1")
	ops := owning(team("ops", agent("other"), agent("bot")), "prj_2")
	for _, c := range []struct {
		id             domain.Caller
		project        string
		stale          bool
		create, relink bool
	}{
		{mtls("mate"), "prj_1", false, true, false},
		{mtls("mate"), "prj_2", false, false, false},
		{mtls("mate"), "prj_x", false, false, false},
		{mtls("mate"), "", false, false, false},
		{mtls("mate"), "prj_1", true, false, false},
		{mtls("bot"), "prj_2", false, true, true}, // repo:admin and in the target team
		{mtls("bot"), "prj_x", false, false, false},
		{mtls("bot"), "", false, false, true}, // unlink
		{scoped, "prj_2", false, false, false},
		{mtls("operator"), "prj_1", false, false, false}, // repo:admin alone
		{mtls("everything"), "prj_1", false, true, true}, // as a super admin, for any team
		{mtls("everything"), "prj_x", false, false, false},
		{boss, "prj_1", false, true, true},
		{boss, "prj_x", false, false, false},
		{boss, "prj_1", true, false, false},
	} {
		age := time.Minute
		if c.stale {
			age = 48 * time.Hour
		}
		w.teams(age, eng, ops)
		caller := policy.CallerOf(c.id)
		if got := w.policy().MayCreateFor(caller, "org/new", c.project); got != c.create {
			t.Errorf("%s creates for %q (stale %v): %v", c.id.Subject, c.project, c.stale, got)
		}
		if got := w.policy().MaySetProject(caller, "app", c.project); got != c.relink {
			t.Errorf("%s links to %q (stale %v): %v", c.id.Subject, c.project, c.stale, got)
		}
	}
	// It is no other right on the repository, whoever has it.
	w.teams(time.Minute, eng, ops)
	if got := w.rights(mtls("mate"), "app"); got != "" {
		t.Errorf("repo:create gives %q", got)
	}
	var none *policy.Policy
	if none.MayCreateFor(policy.CallerOf(boss), "x", "prj_1") || none.MaySetProject(policy.CallerOf(boss), "x", "") {
		t.Error("allowed without a policy")
	}
}

func TestEvalOwnRepositories(t *testing.T) {
	w := newProjectWorld(t, teamAccessTemplate(t))
	w.repo("app", "prj_1", "main")
	eng, ops := owning(team("eng", agent("bot")), "prj_1"), owning(team("ops", agent("other")), "prj_2")
	w.teams(time.Minute, eng, ops)
	eval := func(resource map[string]string, anywhere bool) *policy.Evaluator {
		t.Helper()
		snap := w.Snapshot(t.Context())
		people, err := principal.People(t.Context(), w.st, snap.Policy, snap.Teams)
		if err != nil {
			t.Fatal(err)
		}
		return policy.NewEvaluator(snap.Policy, people, resource, anywhere)
	}
	feat, main := map[string]string{"repo": "app", "branch": "feat/x"}, map[string]string{"repo": "app", "branch": "main"}
	for _, c := range []struct {
		who, capability string
		resource        map[string]string
		want            bool
	}{
		{"bot", "repo:write", feat, true},
		{"bot", "repo:write", main, false},
		{"bot", "repo:write", map[string]string{"repo": "app"}, false}, // a limited grant never looks global
		{"bot", "repo:read", feat, true},
		{"bot", "repo:write", nil, true},
		{"bot", "repo:create", map[string]string{"repo": "new"}, true},
		{"other", "repo:read", feat, false},
		{"other", "repo:read", nil, false}, // its project has no repository
		{"other", "repo:create", nil, true},
		{"nobody", "repo:create", nil, false},
		{"nobody", "repo:read", nil, false},
	} {
		d := eval(c.resource, c.resource == nil).May(c.who, c.capability)
		if d.GetAllowed() != c.want {
			t.Errorf("%s %s on %v = %v, want %v", c.who, c.capability, c.resource, d, c.want)
		}
	}
	var names []string
	for _, d := range eval(feat, false).WhoMay("repo:write", "") {
		names = append(names, d.GetPrincipal())
	}
	if !slices.Equal(names, []string{"bot", "sub-boss"}) {
		t.Errorf("who may push = %q, want the member and the super admin", names)
	}

	w.teams(48*time.Hour, eng, ops)
	if d := eval(feat, false).May("bot", "repo:read"); d.GetAllowed() || d.GetDeniedReason() != "team_membership_unknown" {
		t.Errorf("while stale: %v", d)
	}
}

func TestOwnRepositoryWarnings(t *testing.T) {
	template := mustParse(t, teamAccessTemplate(t))
	if w := template.WithTeams(teamsAged(time.Minute)).Warnings(); len(w) > 0 {
		t.Errorf("template: %q", w)
	}
	if !template.NeedsHive() {
		t.Error("the template does not depend on Hive")
	}
	if err := template.CheckAssertions(); err != nil {
		t.Error(err)
	}
	if w := template.WithTeams(teamsAged(48 * time.Hour)).Warnings(); len(w) != 1 || !strings.Contains(w[0], "team grants have stopped") {
		t.Errorf("template with old teams: %q", w)
	}
	for doc, want := range map[string]string{
		`{"repo": "self", "principals": ["*"], "capabilities": ["pr:merge"]}`:                                         "every team strong rights on the repositories of its projects: pr:merge",
		`{"repo": "self", "principals": ["*"], "capabilities": ["repo:write"]}`:                                       "every team strong rights",
		`{"repo": "self", "principals": ["team:eng"], "capabilities": ["repo:admin"]}`:                                `team "eng" strong rights: repo:admin`,
		`{"repo": "self", "principals": ["*"], "capabilities": ["repo:write"], "branches": ["!~DEFAULT_BRANCH"]}`:     "",
		`{"repo": "self:lead", "principals": ["*"], "capabilities": ["pr:merge"]}`:                                    "",
		`{"repo": "self:lead", "principals": ["*"], "capabilities": ["repo:admin"]}`:                                  "strong rights on the repositories of its projects: repo:admin",
		`{"repo": "*", "principals": ["team:eng"], "capabilities": ["repo:write"], "branches": ["!~DEFAULT_BRANCH"]}`: `"eng" strong rights: repo:write`,
	} {
		w := mustParse(t, `{"combine": [`+doc+`]}`).WithTeams(teamsAged(time.Minute, team("eng"))).Warnings()
		if want == "" && len(w) > 0 || want != "" && (len(w) != 1 || !strings.Contains(w[0], want)) {
			t.Errorf("%s: %q, want %q", doc, w, want)
		}
	}
}

// Delegated admins may not give the new rights that go beyond theirs.
func TestDelegatedOwnRepositories(t *testing.T) {
	old := mustParse(t, `{"groups": {"admin": ["root"]}, "combine": []}`)
	caller := policy.Caller{Subject: "ops", Username: "ops"}
	for rule, ok := range map[string]bool{
		`{"repo": "self", "principals": ["bot"], "capabilities": ["repo:read", "pr:write"]}`:                        true,
		`{"repo": "self", "principals": ["*"], "capabilities": ["repo:read"]}`:                                      false,
		`{"repo": "self", "principals": ["bot"], "capabilities": ["repo:create"]}`:                                  false,
		`{"repo": "self", "principals": ["bot"], "capabilities": ["repo:write"], "branches": ["feat/*"]}`:           false,
		`{"repo": "flow", "principals": ["bot"], "capabilities": ["repo:write"], "branches": ["!~DEFAULT_BRANCH"]}`: false,
		`{"repo": "self:lead", "principals": ["bot"], "capabilities": ["repo:write"], "branches": ["feat/*"]}`:      false,
		`{"repo": "self:lead", "principals": ["bot"], "capabilities": ["pr:merge"]}`:                                false,
		`{"repo": "self:lead", "principals": ["bot"], "capabilities": ["webhook:admin"]}`:                           false,
		`{"repo": "self", "principals": ["bot"], "capabilities": ["webhook:admin"]}`:                                false,
	} {
		proposed := mustParse(t, `{"groups": {"admin": ["root"]}, "combine": [`+rule+`]}`)
		if err := policy.CheckDelegated(t.Context(), nil, old, proposed, caller); (err == nil) != ok {
			t.Errorf("%s: %v, want allowed %v", rule, err, ok)
		}
	}
}
