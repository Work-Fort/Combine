package repoproject_test

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/repoproject"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

func robot(name string) domain.Caller {
	return domain.Caller{Subject: name, Username: name, AuthMethod: "mtls", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: name}}
}

func TestService(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	be := backend.New(ctx, st, backend.BackendConfig{Ports: testports.WithRepos(t.TempDir(), dir)}, log.New(io.Discard))
	pol, err := policy.Parse([]byte(`{"combine": [
		{"principals": ["*"], "grants": [{"permission": "combine:repo:read", "scope": {"repo": "self"}}, {"permission": "combine:repo:create", "scope": {"repo": "self"}}]},
		{"repo": "*", "principals": ["lead"], "capabilities": ["repo:admin"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	member := func(names ...string) (out []domain.TeamMember) {
		for _, n := range names {
			out = append(out, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: n}})
		}
		return out
	}
	if err := st.ReplaceTeamDirectory(ctx, "e", []domain.Team{
		{ID: "t1", Slug: "eng", Members: member("dev", "lead"), Projects: []domain.TeamProject{{ID: "prj_1"}, {ID: "prj_1b"}, {ID: "prj_both"}}},
		{ID: "t2", Slug: "ops", Members: member("other"), Projects: []domain.TeamProject{{ID: "prj_2"}, {ID: "prj_both"}}},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	provider := policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true, Git: git.NewRepositories(dir)})
	s := repoproject.New(provider, be)
	reads := func(who, repo string) bool {
		return provider.Snapshot(ctx).Policy.Allows(policy.CallerOf(robot(who)), "repo:read", repo, "")
	}
	create := func(who, name, project string, want error) {
		t.Helper()
		_, err := s.Create(ctx, robot(who), nil, name, domain.RepoOptions{ProjectID: project, Description: who})
		if !errors.Is(err, want) || want == nil && err != nil {
			t.Errorf("%s creates %q for %q: %v, want %v", who, name, project, err, want)
		}
	}
	link := func(who, name, project string, want error) {
		t.Helper()
		if err := s.SetProject(ctx, robot(who), name, project); !errors.Is(err, want) || want == nil && err != nil {
			t.Errorf("%s links %q to %q: %v, want %v", who, name, project, err, want)
		}
	}

	create("dev", "org/app", "prj_1", nil)
	create("dev", "org/x", "prj_2", repoproject.ErrForbidden)
	create("dev", "org/x", "prj_both", repoproject.ErrForbidden)
	create("dev", "org/x", "prj_gone", repoproject.ErrForbidden)
	create("dev", "org/x", "", repoproject.ErrNoProject)
	if !reads("dev", "org/app") || reads("other", "org/app") {
		t.Error("the new repository is not for its team alone")
	}
	if !s.ProjectKnown(ctx, "prj_1") || s.ProjectKnown(ctx, "prj_both") || s.ProjectKnown(ctx, "prj_gone") {
		t.Error("ProjectKnown is wrong")
	}

	// A taken name is a conflict, however it is written, and changes nothing.
	for _, name := range []string{"org/app", "/org/app.git", "x/../org/app", "org//app", "\x1b[1morg/app"} {
		create("other", name, "prj_2", domain.ErrRepoExist)
	}
	var invalid *domain.InvalidRepoNameError
	for _, name := range []string{"", "/", "..", "org/app.git/x", "org/app.git.git", "org/a pp"} {
		if _, err := s.Create(ctx, robot("other"), nil, name, domain.RepoOptions{ProjectID: "prj_2"}); !errors.As(err, &invalid) {
			t.Errorf("create %q: %v", name, err)
		}
	}
	repos, err := st.ListRepos(ctx)
	if err != nil || len(repos) != 1 || repos[0].ProjectID != "prj_1" || repos[0].Description != "dev" {
		t.Errorf("repositories = %+v, %v", repos, err)
	}

	link("dev", "org/app", "prj_1b", repoproject.ErrForbidden) // no repo:admin
	link("other", "org/app", "prj_2", repoproject.ErrForbidden)
	link("lead", "org/app", "prj_2", repoproject.ErrForbidden) // not in the target team
	link("lead", "org/none", "prj_1", domain.ErrRepoNotFound)
	link("lead", "org/app", "prj_1b", nil)

	// Writing back an old copy must not undo the change.
	repos[0].Description = "late"
	if err := st.UpdateRepo(ctx, repos[0]); err != nil {
		t.Fatal(err)
	}
	if got, err := be.Repository(ctx, "org/app"); err != nil || got.ProjectID != "prj_1b" || got.Description != "late" {
		t.Errorf("after a late write: %+v, %v", got, err)
	}
	link("lead", "org/app", "", nil)
	if reads("dev", "org/app") {
		t.Error("the team still has access after the link was removed")
	}
}

// Under a merge policy, an agent with every right that a link needs still can't
// choose the project, and so the Leads.
func TestSetProjectUnderMergePolicy(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	be := backend.New(ctx, st, backend.BackendConfig{Ports: testports.WithRepos(t.TempDir(), dir)}, log.New(io.Discard))
	pol, err := policy.Parse([]byte(`{"combine": [{"repo": "*", "principals": ["lead", "sub-1"], "capabilities": ["repo:admin", "repo:create"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	lead := robot("lead")
	person := domain.Caller{Subject: "sub-1", AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-1"}}
	if err := st.ReplaceTeamDirectory(ctx, "e", []domain.Team{{
		ID: "t1", Slug: "eng", Members: []domain.TeamMember{{Principal: lead.Principal}, {Principal: person.Principal}},
		Projects: []domain.TeamProject{{ID: "prj_1"}, {ID: "prj_led", LeadAgentIDs: []string{"lead"}}},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := repoproject.New(policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true, Git: git.NewRepositories(dir)}), be)
	link := func(who domain.Caller, project string) error {
		return s.SetProject(domain.WithCaller(context.WithoutCancel(ctx), who), who, "app", project)
	}
	if _, err := be.CreateRepository(ctx, "app", nil, domain.RepoOptions{ProjectID: "prj_1"}); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"prj_led", "prj_1"} {
		if err := link(lead, project); err != nil {
			t.Fatalf("without a merge policy: %v", err)
		}
	}
	repo, err := st.GetRepoByName(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMergeCeiling(ctx, domain.MergeCeilingChange{RepoID: repo.ID, Ceiling: domain.MergeCeilingLead, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var refused *domain.MergeCeilingError
	for _, project := range []string{"prj_led", ""} {
		if err := link(lead, project); !errors.As(err, &refused) {
			t.Errorf("agent links to %q: %v", project, err)
		}
	}
	if got, err := st.GetRepoByName(ctx, "app"); err != nil || got.ProjectID != "prj_1" {
		t.Errorf("after refusals: %+v, %v", got, err)
	}
	for _, project := range []string{"prj_led", ""} {
		if err := link(person, project); err != nil {
			t.Errorf("person links to %q: %v", project, err)
		}
	}
}

// copies counts how often a decision reads the rules and teams.
type copies struct {
	domain.Policies
	n int
}

func (c *copies) Current(ctx context.Context) domain.Rules {
	c.n++
	return c.Policies.Current(ctx)
}

// Every refusal comes before any write.
func TestRefusalsWriteNothing(t *testing.T) {
	const rules = `{"combine": [{"repo": "*", "principals": ["lead", "sub-1"], "capabilities": ["repo:admin", "repo:create"]},
		{"repo": "*", "principals": ["reader"], "capabilities": ["repo:read"]}]}`
	lead := robot("lead")
	limited := robot("lead")
	limited.AuthMethod, limited.Scopes = "apikey", []string{"repo:read"}
	noCreate := robot("lead")
	noCreate.AuthMethod, noCreate.Scopes = "apikey", []string{"repo:admin"}
	sameName := domain.Caller{
		Subject: "sub-2", Username: "lead", AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser,
		NameTrust: domain.NameForeign, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-2"},
	}
	for name, c := range map[string]struct {
		caller  domain.Caller
		project string
		age     time.Duration // of the copy of the teams
		policy  string
		allowed bool
	}{
		"allowed":                     {lead, "prj_2", 0, rules, true},
		"unknown project":             {lead, "prj_gone", 0, rules, false},
		"project of several teams":    {lead, "prj_both", 0, rules, false},
		"old copy of the teams":       {lead, "prj_2", domain.DefaultHiveTeamStaleAfter + time.Minute, rules, false},
		"key for reading":             {limited, "prj_2", 0, rules, false},
		"key without repo:create":     {noCreate, "prj_2", 0, rules, false},
		"name of somebody else":       {sameName, "prj_2", 0, rules, false},
		"nobody":                      {domain.Caller{}, "prj_2", 0, rules, false},
		"no rights on the repository": {robot("reader"), "prj_2", 0, rules, false},
		"no policy":                   {lead, "prj_2", 0, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, err := sqlite.Open("")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if c.policy != "" {
				pol, err := policy.Parse([]byte(c.policy))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.ReplaceTeamDirectory(ctx, "e", []domain.Team{
				{ID: "t1", Slug: "eng", Members: []domain.TeamMember{{Principal: lead.Principal}}, Projects: []domain.TeamProject{{ID: "prj_1"}, {ID: "prj_2"}, {ID: "prj_both"}}},
				{ID: "t2", Slug: "ops", Projects: []domain.TeamProject{{ID: "prj_both"}}},
			}, time.Now().Add(-c.age)); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			be := backend.New(ctx, st, backend.BackendConfig{Ports: testports.WithRepos(t.TempDir(), dir)}, log.New(io.Discard))
			if _, err := be.CreateRepository(ctx, "app", nil, domain.RepoOptions{ProjectID: "prj_1"}); err != nil {
				t.Fatal(err)
			}
			read := &copies{Policies: policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true, Git: git.NewRepositories(dir)})}
			s := repoproject.New(read, be)

			err = s.SetProject(ctx, c.caller, "app", c.project)
			if c.allowed != (err == nil) || !c.allowed && !errors.Is(err, repoproject.ErrForbidden) {
				t.Errorf("link: %v", err)
			}
			if read.n != 1 {
				t.Errorf("the link was decided with %d copies of the rules, not one", read.n)
			}
			_, err = s.Create(ctx, c.caller, nil, "new", domain.RepoOptions{ProjectID: c.project})
			if c.allowed != (err == nil) || !c.allowed && !errors.Is(err, repoproject.ErrForbidden) {
				t.Errorf("create: %v", err)
			}
			if c.allowed {
				return
			}
			repos, err := st.ListRepos(ctx)
			if err != nil || len(repos) != 1 || repos[0].ProjectID != "prj_1" {
				t.Errorf("after refusals: %+v, %v", repos, err)
			}
			if onDisk, err := os.ReadDir(dir); err != nil || len(onDisk) != 1 {
				t.Errorf("on disk after refusals: %v, %v", onDisk, err)
			}
		})
	}
}
