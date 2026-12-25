package policy_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func agent(name string) domain.Principal { return domain.Principal{Kind: "agent", ID: name} }
func person(sub string) domain.Principal { return domain.Principal{Kind: "user", ID: sub} }

func team(slug string, members ...domain.Principal) domain.Team {
	t := domain.Team{ID: "tm_" + slug, Slug: slug}
	for _, m := range members {
		t.Members = append(t.Members, domain.TeamMember{Principal: m, Username: "name-of-" + m.ID})
	}
	return t
}

// teamsAged returns teams last confirmed age ago, with the default settings.
func teamsAged(age time.Duration, teams ...domain.Team) *policy.Teams {
	return policy.NewTeams(true, domain.TeamDirectory{ETag: "e", Teams: teams, CheckedAt: time.Now().Add(-age)},
		domain.TeamSyncSettings{Interval: 30 * time.Second, StaleAfter: 24 * time.Hour})
}

func mtls(name string) auth.Identity {
	return auth.Identity{Subject: name, Username: name, AuthMethod: "mtls", Type: "agent", Principal: agent(name)}
}

func oidc(sub, username string, groups ...string) auth.Identity {
	return auth.Identity{Subject: sub, Username: username, Groups: groups, AuthMethod: "oidc", Type: "user", Principal: person(sub)}
}

func TestTeamGrants(t *testing.T) {
	p := mustParse(t, `{
		"groups": {"team:eng": ["mallory"], "team:ops": ["mallory"], "x": ["mallory"]},
		"combine": [
			{"repo": "eng/*", "principals": ["team:eng"], "capabilities": ["repo:read", "repo:write"], "branches": ["feat/*"]},
			{"repo": "ops", "principals": ["team:ops"], "capabilities": ["*"]},
			{"repo": "grouped", "principals": ["group:team:eng"], "capabilities": ["*"]},
			{"repo": "ghost", "principals": ["team:gone"], "capabilities": ["*"]},
			{"repo": "direct", "principals": ["bot"], "capabilities": ["*"]},
		],
	}`).WithTeams(teamsAged(time.Minute,
		team("eng", agent("bot"), person("sub-alice")),
		team("ops", agent("bot")),
	))
	noProof := mtls("bot")
	noProof.Principal = domain.Principal{}

	for name, c := range map[string]struct {
		id                 auth.Identity
		repo, branch, caps string
		want               bool
	}{
		"agent member":                 {mtls("bot"), "eng/app", "feat/x", "repo:write", true},
		"branch limit applies":         {mtls("bot"), "eng/app", "main", "repo:write", false},
		"capability limit applies":     {mtls("bot"), "eng/app", "feat/x", "repo:admin", false},
		"member of several teams":      {mtls("bot"), "ops", "", "repo:admin", true},
		"user member":                  {oidc("sub-alice", "alice"), "eng/app", "feat/x", "repo:write", true},
		"user not in the other team":   {oidc("sub-alice", "alice"), "ops", "", "repo:read", false},
		"renamed user stays a member":  {oidc("sub-alice", "renamed"), "eng/app", "", "repo:read", true},
		"agent named like a user's ID": {mtls("sub-alice"), "eng/app", "", "repo:read", false},
		"agent named like a username":  {mtls("name-of-sub-alice"), "eng/app", "", "repo:read", false},
		"user whose ID is an agent":    {oidc("bot", "x"), "eng/app", "", "repo:read", false},
		"user named like an agent":     {oidc("sub-x", "bot"), "eng/app", "", "repo:read", false},
		"credential without proof":     {noProof, "eng/app", "", "repo:read", false},
		"direct grant without proof":   {noProof, "direct", "", "repo:read", true},
		"token claims team:eng":        {oidc("s", "mallory", "team:eng", " team:ops", "eng"), "eng/app", "", "repo:read", false},
		"token claims the other team":  {oidc("s", "mallory", "team:ops"), "ops", "", "repo:read", false},
		"group named like a team":      {oidc("s", "mallory"), "grouped", "", "repo:read", false},
		"subject named like a team":    {oidc("team:eng", "team:ops", "team:eng"), "eng/app", "", "repo:read", false},
		"unknown team":                 {mtls("bot"), "ghost", "", "repo:read", false},
		"anonymous":                    {auth.Identity{}, "eng/app", "", "repo:read", false},
	} {
		if got := p.Allows(policy.CallerOf(c.id), c.caps, c.repo, c.branch); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}

	scoped := mtls("bot")
	scoped.Scopes = []string{"repo:read"}
	if p.Allows(policy.CallerOf(scoped), "repo:write", "eng/app", "feat/x") {
		t.Error("token scopes ignored for a team grant")
	}
}

func TestTeamGrantsExpire(t *testing.T) {
	doc := `{"groups":{"super_admin":["sub-kazw"]},"combine":[
		{"repo":"*","principals":["team:eng"],"capabilities":["repo:read"]},
		{"repo":"*","principals":["direct"],"capabilities":["repo:read"]}]}`
	members := team("eng", agent("bot"))
	never := policy.NewTeams(true, domain.TeamDirectory{Teams: []domain.Team{members}}, domain.TeamSyncSettings{StaleAfter: time.Hour})
	off := policy.NewTeams(false, domain.TeamDirectory{Teams: []domain.Team{members}, CheckedAt: time.Now()}, domain.TeamSyncSettings{StaleAfter: time.Hour})

	for name, c := range map[string]struct {
		teams *policy.Teams
		state policy.TeamState
		warn  string
	}{
		"fresh":          {teamsAged(0, members), policy.TeamsActive, ""},
		"almost stale":   {teamsAged(24*time.Hour-time.Minute, members), policy.TeamsActive, ""},
		"stale":          {teamsAged(24*time.Hour, members), policy.TeamsStale, "have stopped"},
		"from a future":  {teamsAged(-time.Hour, members), policy.TeamsStale, "have stopped"},
		"never synced":   {never, policy.TeamsNeverSynced, "never been synced"},
		"not configured": {off, policy.TeamsOff, "not configured"},
		"nil":            {nil, policy.TeamsOff, "not configured"},
	} {
		p := mustParse(t, doc).WithTeams(c.teams)
		if c.teams.State() != c.state {
			t.Errorf("%s: state = %s, want %s", name, c.teams.State(), c.state)
		}
		want := c.state == policy.TeamsActive
		if got := p.Allows(policy.CallerOf(mtls("bot")), "repo:read", "app", ""); got != want {
			t.Errorf("%s: team grant = %v, want %v", name, got, want)
		}
		if got := len(c.teams.Of(agent("bot"))) == 1; got != want {
			t.Errorf("%s: Of = %v", name, c.teams.Of(agent("bot")))
		}
		// Direct grants and super admins never depend on Hive.
		if !p.Allows(policy.CallerOf(mtls("direct")), "repo:read", "app", "") ||
			!p.Allows(policy.CallerOf(oidc("sub-kazw", "kazw")), "policy:admin", "", "") {
			t.Errorf("%s: direct or super admin access lost", name)
		}
		if got := strings.Join(p.TeamWarnings(), "\n"); (c.warn == "") != (got == "") || !strings.Contains(got, c.warn) {
			t.Errorf("%s: warnings = %q, want %q", name, got, c.warn)
		}
	}
}

// A project that several teams list has no owner, whatever the order.
func TestProjectOwner(t *testing.T) {
	owning := func(slug string, who domain.Principal, projects ...string) domain.Team {
		tm := team(slug, who)
		for _, id := range projects {
			tm.Projects = append(tm.Projects, domain.TeamProject{ID: id, Name: id})
		}
		return tm
	}
	a := owning("a", person("alice"), "prj_a", "prj_shared")
	b := owning("b", person("bob"), "prj_shared", "prj_b")
	c := owning("c", person("carol"), "prj_shared")
	want := map[string][]string{"alice": {"prj_a"}, "bob": {"prj_b"}, "carol": {}}

	for _, order := range [][]domain.Team{{a, b}, {b, a}, {a, b, c}, {a, c, b}, {b, a, c}, {b, c, a}, {c, a, b}, {c, b, a}} {
		var slugs []string
		for _, tm := range order {
			slugs = append(slugs, tm.Slug)
		}
		teams := teamsAged(0, order...)
		for _, tm := range order {
			who := tm.Members[0].Principal
			if got := teams.ProjectsOf(who); !slices.Equal(got, want[who.ID]) {
				t.Errorf("%v: ProjectsOf(%s) = %v, want %v", slugs, who.ID, got, want[who.ID])
			}
			for _, id := range []string{"prj_a", "prj_b", "prj_shared"} {
				if got := teams.OwnsProject(who, id); got != slices.Contains(want[who.ID], id) {
					t.Errorf("%v: OwnsProject(%s, %s) = %v", slugs, who.ID, id, got)
				}
			}
		}
		if teams.HasProject("prj_shared") || !teams.HasProject("prj_a") {
			t.Errorf("%v: wrong projects have an owner", slugs)
		}
	}
}

func TestTeamsNeverGrantSuperAdmin(t *testing.T) {
	if _, err := policy.Parse([]byte(`{"groups":{"super_admin":["kazw","team:eng"]}}`)); err == nil {
		t.Error("team accepted as a super admin")
	}
	if _, err := policy.Parse([]byte(`{"combine":[{"repo":"*","principals":["team:"],"capabilities":["*"]}]}`)); err == nil {
		t.Error("empty team slug accepted")
	}
	teams := teamsAged(0, team("eng", person("sub-alice")))
	empty := &policy.Policy{}
	for _, doc := range []string{
		`{"groups":{"ops":["team:eng"]}}`,
		`{"groups":{"team:eng":[]}}`,
	} {
		if err := policy.CheckTeams(teams, empty, mustParse(t, doc)); !errors.Is(err, policy.ErrInvalidTeams) {
			t.Errorf("%s: %v", doc, err)
		}
	}
	// Even a document that names a team anyway, and every capability.
	p := mustParse(t, `{"combine":[{"repo":"*","principals":["team:eng"],"capabilities":["*"]}]}`).WithTeams(teams)
	p.Groups["super_admin"] = []string{"team:eng"}
	for _, id := range []auth.Identity{oidc("sub-alice", "alice"), oidc("team:eng", "team:eng")} {
		if p.IsSuperAdmin(policy.CallerOf(id)) || p.ListedSuperAdmin(policy.CallerOf(id)) {
			t.Errorf("%s is a super admin through a team", id.Username)
		}
	}
}

func TestCheckTeams(t *testing.T) {
	doc := func(principals string) *policy.Policy {
		return mustParse(t, `{"combine":[{"repo":"*","principals":[`+principals+`],"capabilities":["repo:read"]}]}`)
	}
	synced := teamsAged(0, team("eng"), team("ops"))
	never := policy.NewTeams(true, domain.TeamDirectory{}, domain.TeamSyncSettings{StaleAfter: time.Hour})
	for name, c := range map[string]struct {
		teams    *policy.Teams
		old, new string
		want     string // "" accepts
	}{
		"known":                {synced, `"a"`, `"a","team:eng"`, ""},
		"unknown":              {synced, `"a"`, `"team:nope"`, "does not exist"},
		"unknown, padded":      {synced, `"a"`, `" team:nope"`, "does not exist"},
		"known while stale":    {teamsAged(48*time.Hour, team("eng")), `"a"`, `"team:eng"`, ""},
		"never synced":         {never, `"a"`, `"team:eng"`, "never been synced"},
		"not configured":       {nil, `"a"`, `"team:eng"`, "not configured"},
		"deleted stays":        {synced, `"team:gone"`, `"team:gone","b"`, ""},
		"deleted is removed":   {synced, `"team:gone"`, `"b"`, ""},
		"kept without Hive":    {nil, `"team:eng"`, `"team:eng","b"`, ""},
		"unknown next to gone": {synced, `"team:gone"`, `"team:gone","team:nope"`, `"nope"`},
	} {
		err := policy.CheckTeams(c.teams, doc(c.old), doc(c.new))
		if c.want == "" && err != nil || c.want != "" && (!errors.Is(err, policy.ErrInvalidTeams) || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
	if w := doc(`"team:eng","team:gone"`).WithTeams(synced).TeamWarnings(); len(w) != 1 || !strings.Contains(w[0], `"gone"`) {
		t.Errorf("warnings = %q", w)
	}
}

func TestDelegatedTeamRules(t *testing.T) {
	old := mustParse(t, `{
		"groups": {"bots": []},
		"combine": [
			{"repo":"*","principals":["team:infra"],"capabilities":["*"]},
			{"repo":"*","principals":["onboarder"],"capabilities":["policy:onboard"]},
		],
	}`).WithTeams(teamsAged(48*time.Hour, team("infra", agent("root-bot"), person("sub-kaz")), team("own", agent("onboarder")), team("eng", agent("bot"))))
	caller := policy.CallerOf(mtls("onboarder"))
	rule := func(principal string) func(*policy.Policy) {
		return func(p *policy.Policy) {
			p.Combine = append(p.Combine, policy.Rule{Repo: "a", Principals: []string{principal}, Capabilities: []string{"repo:read"}})
		}
	}
	member := func(name string) func(*policy.Policy) {
		return func(p *policy.Policy) { p.Groups["bots"] = []string{name} }
	}
	for name, c := range map[string]struct {
		change func(*policy.Policy)
		ok     bool
	}{
		"ordinary team":                  {rule("team:eng"), true},
		"protected team":                 {rule("team:infra"), false},
		"own team":                       {rule("team:own"), false},
		"member of a protected team":     {member("root-bot"), false},
		"its user by ID":                 {member("sub-kaz"), false},
		"its user by username":           {member("name-of-sub-kaz"), false},
		"rule for protected team member": {rule("root-bot"), false},
		"other member":                   {member("bot"), true},
	} {
		next := old.Clone()
		c.change(next)
		if err := policy.CheckDelegated(t.Context(), nil, old, next, caller); (err == nil) != c.ok || err != nil && !errors.Is(err, policy.ErrProtected) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The server (Provider) and the hooks (Resolve) must agree on synced teams.
func TestTeamsFromDatabase(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := policy.Save(ctx, st, mustParse(t, `{"combine":[{"repo":"*","principals":["team:eng"],"capabilities":["repo:write"]}]}`), 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	boot := policy.Bootstrap{HiveTeams: true}
	provider := policy.NewProvider(st, nil, boot)
	check := func(step string, want bool) {
		t.Helper()
		provider.Invalidate()
		snap, err := policy.Resolve(ctx, st, nil, boot)
		if err != nil {
			t.Fatal(err)
		}
		for who, p := range map[string]*policy.Policy{"hook": snap.Policy, "server": provider.Snapshot(ctx).Policy} {
			if got := p.Allows(policy.CallerOf(mtls("bot")), "repo:write", "app", "main"); got != want {
				t.Errorf("%s: %s = %v, want %v", step, who, got, want)
			}
		}
	}
	save := func(etag string, age time.Duration, teams ...domain.Team) {
		t.Helper()
		if err := st.ReplaceTeamDirectory(ctx, etag, teams, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	check("never synced", false)
	save("e-2", 0, team("eng", agent("bot")))
	check("member", true)
	save("e-1", 0, team("eng"))
	check("removed", false)
	save("e-3", 23*time.Hour, team("eng", agent("bot")))
	check("23h old", true)
	if err := st.SetSetting(ctx, domain.SettingHiveTeamStaleAfter, "2h"); err != nil {
		t.Fatal(err)
	}
	check("over a shorter limit", false)
	if err := st.ConfirmTeamDirectory(ctx, "e-3", time.Now()); err != nil {
		t.Fatal(err)
	}
	check("confirmed by a 304", true)
	if err := st.RecordTeamSyncFailure(ctx, "down", time.Now()); err != nil {
		t.Fatal(err)
	}
	check("one failure", true)
	if w := provider.Snapshot(ctx).Policy.TeamWarnings(); !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "sync is failing") }) {
		t.Errorf("warnings = %q", w)
	}

	if snap, err := policy.Resolve(ctx, st, nil, policy.Bootstrap{}); err != nil ||
		snap.Policy.Allows(policy.CallerOf(mtls("bot")), "repo:write", "app", "main") {
		t.Errorf("team grant without a Hive URL (%v)", err)
	}
}
