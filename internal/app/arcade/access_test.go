package arcade_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/app/arcade"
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

func build(project string) domain.GameBuild {
	return domain.GameBuild{ProjectID: project, GameID: "game_1", Digest: "abc"}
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

// expect checks MayOpen and the list for one player against want.
func expect(t *testing.T, a *arcade.Access, sub string, want ...string) {
	t.Helper()
	player := domain.Player{Subject: sub}
	ids, all := a.Projects(t.Context(), player).IDs()
	if all || !slices.Equal(ids, want) {
		t.Errorf("%q: projects = %q, all %t, want %q", sub, ids, all, want)
	}
	for _, p := range []string{"prj_1", "prj_2", "prj_3", "prj_unknown", "Pong", "red", ""} {
		if got := a.MayOpen(t.Context(), player, build(p)); got != slices.Contains(want, p) {
			t.Errorf("%q may open %q = %t", sub, p, got)
		}
	}
}

func TestTeamMembersOpenGames(t *testing.T) {
	_, provider := setup(t, policy.Bootstrap{HiveTeams: true}, "", time.Minute, twoTeams...)
	a := arcade.NewAccess(provider, "")
	expect(t, a, "sub-alice", "prj_1", "prj_3")
	expect(t, a, "sub-bob", "prj_2")
	expect(t, a, "sub-both", "prj_1", "prj_2", "prj_3")
	// Neither strangers, usernames, agents nor nobody.
	for _, sub := range []string{"sub-carol", "alice", "robot", ""} {
		expect(t, a, sub)
	}
	expect(t, nil, "sub-alice")
	expect(t, arcade.FromContext(context.Background()), "sub-alice")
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
			expect(t, arcade.NewAccess(provider, ""), "sub-alice")
		})
	}
}

func TestStaleSetting(t *testing.T) {
	st, provider := setup(t, policy.Bootstrap{HiveTeams: true}, "", 2*time.Hour, twoTeams...)
	a := arcade.NewAccess(provider, "")
	expect(t, a, "sub-bob", "prj_2")
	if err := st.SetSetting(t.Context(), domain.SettingHiveTeamStaleAfter, "1h"); err != nil {
		t.Fatal(err)
	}
	provider.Invalidate()
	expect(t, a, "sub-bob")
}

func TestLocalOwnerOpensEverything(t *testing.T) {
	_, provider := setup(t, policy.Bootstrap{}, "", time.Minute, twoTeams...)
	a := arcade.NewAccess(provider, "owner")
	if _, all := a.Projects(t.Context(), domain.Player{Subject: "owner"}).IDs(); !all || !a.MayOpen(t.Context(), domain.Player{Subject: "owner"}, build("anything")) {
		t.Error("the owner may not open every game")
	}
	expect(t, a, "sub-alice")
	expect(t, a, "")
}

func TestPlayer(t *testing.T) {
	_, provider := setup(t, policy.Bootstrap{HiveTeams: true, Admins: []string{"root"}}, `{
		"groups": {"super_admin": ["sub-super"]},
		"combine": [
			{"repo": "*", "principals": ["pylon", "sub-alice"], "capabilities": ["arcade:act-for-player"]},
			{"repo": "*", "principals": ["ops"], "capabilities": ["*"]}
		]}`, time.Minute, twoTeams...)
	a := arcade.NewAccess(provider, "")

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
		"Pylon's key":                   {scoped(service("pylon"), policy.CapActForPlayer), "sub-alice", "sub-alice"},
		"Pylon's key without the scope": {scoped(service("pylon"), "repo:read"), "sub-alice", ""},
		"service without it":            {service("flow"), "sub-alice", ""},
		"service with every capability": {service("ops"), "sub-alice", ""},
		"bootstrap admin":               {service("root"), "sub-alice", ""},
		"nobody":                        {auth.Identity{}, "", ""},
	} {
		got, err := a.Player(t.Context(), c.caller, c.named)
		if got.Subject != c.want || errors.Is(err, domain.ErrNoPlayer) != (c.want == "") {
			t.Errorf("%s: player %q, %v; want %q", name, got.Subject, err, c.want)
		}
	}

	// A service that names a player by username gets that of nobody.
	player, err := a.Player(t.Context(), service("pylon"), "alice")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, a, player.Subject)

	_, legacy := setup(t, policy.Bootstrap{HiveTeams: true}, "", time.Minute, twoTeams...)
	if _, err := arcade.NewAccess(legacy, "").Player(t.Context(), service("pylon"), "sub-alice"); !errors.Is(err, domain.ErrNoPlayer) {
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
	a := arcade.NewAccess(provider, "")
	set := a.Projects(t.Context(), domain.Player{Subject: "u7-3"})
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
