package appaccess_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func user(id string) domain.Principal { return domain.Principal{Kind: domain.PrincipalUser, ID: id} }
func bot(id string) domain.Principal  { return domain.Principal{Kind: domain.PrincipalAgent, ID: id} }

func person(sub, username string) auth.Identity {
	return auth.Identity{Subject: sub, Username: username, AuthMethod: auth.AuthMethodOIDC, Type: domain.IdentityTypeUser, Principal: user(sub)}
}

func service(name string) auth.Identity {
	return auth.Identity{Subject: name, Username: name, NameTrust: auth.NameVouched, AuthMethod: "mtls", Type: domain.IdentityTypeAgent, Principal: bot(name)}
}

func build(project string) domain.AppBuild {
	return domain.AppBuild{ProjectID: project, AppID: "app_1", Digest: "abc"}
}

// setup returns a store with teams, last synced age ago, and a policy.
func setup(t *testing.T, bootstrap policy.Bootstrap, doc string, age time.Duration, teams ...domain.Team) (domain.Store, *policy.Provider) {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if teams != nil {
		if err := st.ReplaceTeamDirectory(t.Context(), "e", teams, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	if doc != "" {
		pol, err := policy.Parse([]byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := policy.Save(t.Context(), st, pol, 0, "test", ""); err != nil {
			t.Fatal(err)
		}
	}
	return st, policy.NewProvider(st, nil, bootstrap)
}

var twoTeams = []domain.Team{
	{ID: "t1", Slug: "red", Members: []domain.TeamMember{
		{Principal: user("sub-alice"), Username: "alice"}, {Principal: user("sub-both"), Username: "both"}, {Principal: bot("robot"), Username: "robot"},
	}, Projects: []domain.TeamProject{{ID: "prj_1", Name: "Pong"}, {ID: "prj_3", Name: "Snake"}}},
	{ID: "t2", Slug: "blue", Members: []domain.TeamMember{
		{Principal: user("sub-bob"), Username: "bob"}, {Principal: user("sub-both"), Username: "both"},
	}, Projects: []domain.TeamProject{{ID: "prj_2", Name: "prj_1"}}},
}

// expect checks MayOpen and the list for one user against want.
func expect(t *testing.T, a *appaccess.Access, sub string, want ...string) {
	t.Helper()
	who := domain.AppUser{Subject: sub}
	ids, all := a.Projects(t.Context(), who).IDs()
	if all || !slices.Equal(ids, want) {
		t.Errorf("%q: projects = %q, all %t, want %q", sub, ids, all, want)
	}
	for _, p := range []string{"prj_1", "prj_2", "prj_3", "prj_unknown", "Pong", "red", ""} {
		if got, err := a.MayOpen(t.Context(), who, build(p)); err != nil || got != slices.Contains(want, p) {
			t.Errorf("%q may open %q = %t, %v", sub, p, got, err)
		}
	}
}

func TestTeamMembersOpenApps(t *testing.T) {
	_, provider := setup(t, policy.Bootstrap{HiveTeams: true}, "", time.Minute, twoTeams...)
	a := appaccess.NewAccess(provider, nil, "")
	expect(t, a, "sub-alice", "prj_1", "prj_3")
	expect(t, a, "sub-bob", "prj_2")
	expect(t, a, "sub-both", "prj_1", "prj_2", "prj_3")
	// Neither strangers, usernames, agents nor nobody.
	for _, sub := range []string{"sub-carol", "alice", "robot", ""} {
		expect(t, a, sub)
	}
	expect(t, nil, "sub-alice")
	expect(t, appaccess.FromContext(context.Background()), "sub-alice")
}

func TestNoAccessWithoutCurrentTeams(t *testing.T) {
	for name, c := range map[string]struct {
		hive  bool
		age   time.Duration
		teams []domain.Team
	}{
		"no Hive":      {false, time.Minute, twoTeams},
		"never synced": {true, 0, nil},
		"stale":        {true, domain.DefaultHiveTeamStaleAfter + time.Minute, twoTeams},
	} {
		t.Run(name, func(t *testing.T) {
			_, provider := setup(t, policy.Bootstrap{HiveTeams: c.hive}, "", c.age, c.teams...)
			expect(t, appaccess.NewAccess(provider, nil, ""), "sub-alice")
		})
	}
}

func TestStaleSetting(t *testing.T) {
	st, provider := setup(t, policy.Bootstrap{HiveTeams: true}, "", 2*time.Hour, twoTeams...)
	a := appaccess.NewAccess(provider, nil, "")
	expect(t, a, "sub-bob", "prj_2")
	if err := st.SetSetting(t.Context(), domain.SettingHiveTeamStaleAfter, "1h"); err != nil {
		t.Fatal(err)
	}
	provider.Invalidate()
	expect(t, a, "sub-bob")
}

func TestLocalOwnerOpensEverything(t *testing.T) {
	_, provider := setup(t, policy.Bootstrap{}, "", time.Minute, twoTeams...)
	a := appaccess.NewAccess(provider, nil, "owner")
	if _, all := a.Projects(t.Context(), domain.AppUser{Subject: "owner"}).IDs(); !all {
		t.Error("the owner is not in every team")
	}
	if ok, err := a.MayOpen(t.Context(), domain.AppUser{Subject: "owner"}, build("anything")); !ok || err != nil {
		t.Errorf("the owner may open anything = %t, %v", ok, err)
	}
	expect(t, a, "sub-alice")
	expect(t, a, "")
}

// channels is what teams set, by channel, and where one build was promoted.
type channels struct {
	set      map[string]string
	promoted []string
	err      error
}

func (c channels) GetWebBundleVisibility(_ context.Context, ch domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	v, ok := c.set[ch.Channel]
	if c.err != nil || !ok {
		return nil, cmp.Or(c.err, domain.ErrNotFound)
	}
	return &domain.WebBundleVisibility{WebBundleChannel: ch, Visibility: v}, nil
}

func (c channels) IsWebBundleOpen(context.Context, string, string, string) (bool, error) {
	return c.err == nil && slices.ContainsFunc(c.promoted, func(ch string) bool { return c.set[ch] == domain.VisibilitySignedIn }), c.err
}

func TestOpenedChannels(t *testing.T) {
	_, hive := setup(t, policy.Bootstrap{HiveTeams: true}, "", time.Minute, twoTeams...)
	_, stale := setup(t, policy.Bootstrap{HiveTeams: true}, "", domain.DefaultHiveTeamStaleAfter+time.Minute, twoTeams...)
	_, off := setup(t, policy.Bootstrap{}, "", time.Minute, twoTeams...)
	open := channels{set: map[string]string{"live": domain.VisibilitySignedIn, "test": domain.VisibilityTeam, "odd": "everyone"}, promoted: []string{"live"}}
	never, onTest := open, open
	never.promoted, onTest.promoted = nil, []string{"test", "odd", "new"}
	broken := channels{err: errors.New("database is down")}

	for name, c := range map[string]struct {
		access                  *appaccess.Access
		sub, project            string
		mayOpen, seeLive, fails bool
	}{
		"member":                       {appaccess.NewAccess(hive, never, ""), "sub-alice", "prj_1", true, true, false},
		"stranger":                     {appaccess.NewAccess(hive, open, ""), "sub-bob", "prj_1", true, true, false},
		"in no team":                   {appaccess.NewAccess(hive, open, ""), "sub-carol", "prj_1", true, true, false},
		"never promoted":               {appaccess.NewAccess(hive, never, ""), "sub-bob", "prj_1", false, true, false},
		"promoted on closed channels":  {appaccess.NewAccess(hive, onTest, ""), "sub-bob", "prj_1", false, true, false},
		"nobody":                       {appaccess.NewAccess(hive, open, ""), "", "prj_1", false, false, false},
		"unknown project":              {appaccess.NewAccess(hive, open, ""), "sub-bob", "prj_9", false, false, false},
		"no project":                   {appaccess.NewAccess(hive, open, ""), "sub-bob", "", false, false, false},
		"stale teams":                  {appaccess.NewAccess(stale, open, ""), "sub-bob", "prj_1", false, false, false},
		"no Hive":                      {appaccess.NewAccess(off, open, ""), "sub-bob", "prj_1", false, false, false},
		"local server, not the owner":  {appaccess.NewAccess(off, open, "owner"), "sub-bob", "prj_1", true, true, false},
		"local server, never promoted": {appaccess.NewAccess(off, never, "owner"), "sub-bob", "prj_1", false, true, false},
		"failed lookup":                {appaccess.NewAccess(hive, broken, ""), "sub-bob", "prj_1", false, false, true},
		"member, failed lookup":        {appaccess.NewAccess(hive, broken, ""), "sub-alice", "prj_1", true, true, false},
		"no access rule":               {nil, "sub-alice", "prj_1", false, false, false},
	} {
		user := domain.AppUser{Subject: c.sub}
		if got, err := c.access.MayOpen(t.Context(), user, build(c.project)); got != c.mayOpen || (err != nil) != c.fails {
			t.Errorf("%s: may open = %t, %v", name, got, err)
		}
		channel := domain.WebBundleChannel{ProjectID: c.project, AppID: "app_1", Channel: "live"}
		if got, err := c.access.MaySee(t.Context(), user, channel); got != c.seeLive || (err != nil) != c.fails {
			t.Errorf("%s: may see live = %t, %v", name, got, err)
		}
		// A list decides the same without asking for each entry.
		if c.fails {
			continue
		}
		if got := c.access.Viewer(t.Context(), user).MaySee(c.project, open.set["live"]); got != c.seeLive {
			t.Errorf("%s: may see live in a list = %t", name, got)
		}
	}
	// Each channel counts by itself, and an unknown value is as good as none.
	for _, name := range []string{"test", "odd", "new"} {
		channel := domain.WebBundleChannel{ProjectID: "prj_1", AppID: "app_1", Channel: name}
		if ok, err := appaccess.NewAccess(hive, open, "").MaySee(t.Context(), domain.AppUser{Subject: "sub-bob"}, channel); ok || err != nil {
			t.Errorf("may see %s = %t, %v", name, ok, err)
		}
		if appaccess.NewAccess(hive, open, "").Viewer(t.Context(), domain.AppUser{Subject: "sub-bob"}).MaySee("prj_1", open.set[name]) {
			t.Errorf("may see %s in a list", name)
		}
	}
	// Opening a channel makes nobody a member.
	if ids, all := appaccess.NewAccess(hive, open, "").Projects(t.Context(), domain.AppUser{Subject: "sub-carol"}).IDs(); all || len(ids) != 0 {
		t.Errorf("projects = %q, all %t", ids, all)
	}
}

func TestUser(t *testing.T) {
	_, provider := setup(t, policy.Bootstrap{HiveTeams: true, Admins: []string{"root"}}, `{
		"groups": {"super_admin": ["sub-super"]},
		"combine": [
			{"repo": "*", "principals": ["pylon", "sub-alice"], "capabilities": ["bundle:act-for-user"]},
			{"repo": "*", "principals": ["ops"], "capabilities": ["*"]}
		]}`, time.Minute, twoTeams...)
	a := appaccess.NewAccess(provider, nil, "")

	scoped := func(id auth.Identity, scopes ...string) auth.Identity {
		id.AuthMethod, id.Scopes = "apikey", scopes
		return id
	}
	for name, c := range map[string]struct {
		caller auth.Identity
		named  string
		want   string // empty if refused
	}{
		"person":                        {person("sub-bob", "bob"), "", "sub-bob"},
		"person names another":          {person("sub-bob", "bob"), "sub-alice", ""},
		"person with the permission":    {person("sub-alice", "alice"), "sub-bob", ""},
		"their key":                     {scoped(person("sub-alice", "alice")), "sub-bob", ""},
		"a key is not a sign-in":        {scoped(person("sub-bob", "bob")), "", ""},
		"super admin names another":     {person("sub-super", "super"), "sub-alice", ""},
		"Pylon":                         {service("pylon"), "sub-alice", "sub-alice"},
		"Pylon names nobody":            {service("pylon"), "", ""},
		"Pylon's key":                   {scoped(service("pylon"), policy.CapActForUser), "sub-alice", "sub-alice"},
		"Pylon's key without the scope": {scoped(service("pylon"), "repo:read"), "sub-alice", ""},
		"service without it":            {service("flow"), "sub-alice", ""},
		"service with every capability": {service("ops"), "sub-alice", ""},
		"bootstrap admin":               {service("root"), "sub-alice", ""},
		"nobody":                        {auth.Identity{}, "", ""},
	} {
		got, err := a.User(t.Context(), c.caller, c.named)
		if got.Subject != c.want || errors.Is(err, domain.ErrNoUser) != (c.want == "") {
			t.Errorf("%s: user %q, %v; want %q", name, got.Subject, err, c.want)
		}
	}

	// A service that names a user by username gets that of nobody.
	who, err := a.User(t.Context(), service("pylon"), "alice")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, a, who.Subject)

	_, legacy := setup(t, policy.Bootstrap{HiveTeams: true}, "", time.Minute, twoTeams...)
	if _, err := appaccess.NewAccess(legacy, nil, "").User(t.Context(), service("pylon"), "sub-alice"); !errors.Is(err, domain.ErrNoUser) {
		t.Errorf("without a policy: %v", err)
	}
}

// many returns 1,000 teams with 5 members and 5 projects each, one of which
// everybody is in and which owns 1,000 more.
func many() []domain.Team {
	big := domain.Team{ID: "big", Slug: "big"}
	teams := make([]domain.Team, 0, 1001)
	for i := range 1000 {
		team := domain.Team{ID: fmt.Sprintf("t%d", i), Slug: fmt.Sprintf("t%d", i)}
		for j := range 5 {
			m := domain.TeamMember{Principal: user(fmt.Sprintf("u%d-%d", i, j))}
			team.Members, big.Members = append(team.Members, m), append(big.Members, m)
			team.Projects = append(team.Projects, domain.TeamProject{ID: fmt.Sprintf("p%d-%d", i, j)})
		}
		big.Projects = append(big.Projects, domain.TeamProject{ID: fmt.Sprintf("b%d", i)})
		teams = append(teams, team)
	}
	return append(teams, big)
}

func TestManyUsersAndProjects(t *testing.T) {
	_, provider := setup(t, policy.Bootstrap{HiveTeams: true}, "", time.Minute, many()...)
	a := appaccess.NewAccess(provider, nil, "")
	set := a.Projects(t.Context(), domain.AppUser{Subject: "u7-3"})
	ids, _ := set.IDs()
	if len(ids) != 1005 || !slices.IsSorted(ids) || !set.Has("p7-0") || !set.Has("b999") || set.Has("p8-0") {
		t.Errorf("%d projects", len(ids))
	}
	for _, id := range ids {
		if !set.Has(id) {
			t.Errorf("listed %s, but it may not be opened", id)
		}
	}
}

func BenchmarkAccess(b *testing.B) {
	teams := policy.NewTeams(true, domain.TeamDirectory{Teams: many(), CheckedAt: time.Now()},
		domain.TeamSyncSettings{StaleAfter: domain.DefaultHiveTeamStaleAfter})
	who := user("u7-3")
	b.Run("one", func(b *testing.B) {
		for b.Loop() {
			teams.OwnsProject(who, "b999")
		}
	})
	b.Run("list", func(b *testing.B) {
		for b.Loop() {
			teams.ProjectsOf(who)
		}
	})
}
