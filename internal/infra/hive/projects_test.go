package hive

import (
	"bytes"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"google.golang.org/protobuf/proto"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func directoryJSON(t *testing.T, etag string, projects []*hivev1.DirectoryProject, subs ...string) string {
	t.Helper()
	team := &hivev1.DirectoryTeam{Id: "t1", Slug: "eng", DisplayName: "Eng", Projects: projects}
	for _, s := range subs {
		team.Members = append(team.Members, &hivev1.DirectoryTeamMember{Kind: "user", Principal: s, Username: "name-of-" + s})
	}
	return marshal(t, &hivev1.TeamDirectory{Etag: etag, TeamCount: proto.Int32(1), Teams: []*hivev1.DirectoryTeam{team}})
}

// The team sync alone gives and takes access to apps.
func TestSyncProjects(t *testing.T) {
	ctx := t.Context()
	var body, match string
	s, st, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		// Like Hive, answer 304 to a client that has the current directory.
		if match = r.Header.Get("If-None-Match"); match != "" && strings.Contains(body, `"etag":`+match) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, body)
	})
	provider := policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true})
	access := appaccess.NewAccess(provider, st, "")
	expect := func(step string, want ...string) {
		t.Helper()
		if err := s.Sync(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		provider.Invalidate()
		var got []string
		for _, sub := range []string{"alice", "bob"} {
			ok, err := access.MayOpen(ctx, domain.AppUser{Subject: sub}, domain.AppBuild{ProjectID: "prj_1", AppID: "g", Digest: "d"})
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				got = append(got, sub)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q may open the app, want %q", step, got, want)
		}
	}
	pong := []*hivev1.DirectoryProject{{Id: "prj_1", Name: "Pong"}}

	body = directoryJSON(t, "e1", nil, "alice", "bob")
	if strings.Contains(body, "projects") {
		t.Fatalf("not what a Hive without projects sends: %s", body)
	}
	expect("Hive without projects")
	body = directoryJSON(t, "e2", pong, "alice", "bob")
	expect("Hive with projects", "alice", "bob")
	expect("unchanged", "alice", "bob")
	if match != `"e2"` {
		t.Errorf("If-None-Match = %s", match)
	}
	body = directoryJSON(t, "e3", pong, "bob")
	expect("removed member", "bob")
	body = directoryJSON(t, "e4", nil, "bob")
	expect("project gone")

	// A copy without projects, stored by an older version, is fetched again
	// although the ETag still matches.
	body = directoryJSON(t, "e5", pong, "bob")
	if err := st.ReplaceTeamDirectory(ctx, "e5", []domain.Team{{ID: "t1", Slug: "eng"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	expect("upgrade", "bob")
}

func TestParseProjects(t *testing.T) {
	project := func(ids ...string) (out []*hivev1.DirectoryProject) {
		for _, id := range ids {
			out = append(out, &hivev1.DirectoryProject{Id: id, Name: "Pong"})
		}
		return out
	}
	dir, err := parseDirectory([]byte(directoryJSON(t, "e", project("prj_1", "prj_2"))))
	if err != nil || !reflect.DeepEqual(dir.teams[0].Projects, []domain.TeamProject{{ID: "prj_1", Name: "Pong", LeadAgentIDs: []string{}}, {ID: "prj_2", Name: "Pong", LeadAgentIDs: []string{}}}) {
		t.Fatalf("directory = %+v, %v", dir, err)
	}
	for name, body := range map[string]string{
		"no ID": directoryJSON(t, "e", project("")), "padded ID": directoryJSON(t, "e", project(" prj_1")),
	} {
		if _, err := parseDirectory([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A project that several teams list loses its owner, but the teams still sync.
func TestSyncSharedProject(t *testing.T) {
	ctx := t.Context()
	team := func(slug, member string, projects ...string) *hivev1.DirectoryTeam {
		out := &hivev1.DirectoryTeam{Id: "id-" + slug, Slug: slug, Members: []*hivev1.DirectoryTeamMember{{Kind: "user", Principal: member}}}
		for _, id := range projects {
			out.Projects = append(out.Projects, &hivev1.DirectoryProject{Id: id, Name: id})
		}
		return out
	}
	etag, body := "", ""
	serve := func(tag string, teams ...*hivev1.DirectoryTeam) {
		etag, body = tag, marshal(t, &hivev1.TeamDirectory{Etag: tag, Teams: teams})
	}
	s, st, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"`+etag+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, body)
	})
	var logs bytes.Buffer
	s.logger = log.New(&logs)
	// LoadTeams uses the real time and grants nothing from a future check.
	clock := time.Now().Add(-time.Hour)
	s.now = func() time.Time { return clock }
	sync := func(step string, warnings int) *policy.Teams {
		t.Helper()
		logs.Reset()
		if err := s.Sync(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := strings.Count(logs.String(), "WARN"); got != warnings {
			t.Errorf("%s: %d warnings, want %d: %s", step, got, warnings, &logs)
		}
		teams, err := policy.LoadTeams(ctx, st, true)
		if err != nil {
			t.Fatal(err)
		}
		return teams
	}
	expect := func(step string, teams *policy.Teams, want map[string][]string) {
		t.Helper()
		for who, projects := range want {
			if got := teams.ProjectsOf(domain.Principal{Kind: domain.PrincipalUser, ID: who}); !slices.Equal(got, projects) {
				t.Errorf("%s: %s has projects %v, want %v", step, who, got, projects)
			}
		}
	}

	// Hive's order differs from the stored one, which must not count as a change.
	shared := []*hivev1.DirectoryTeam{team("c", "carol", "prj_y", "prj_x"), team("a", "alice", "prj_a", "prj_x", "prj_y"), team("b", "bob", "prj_x", "prj_b")}
	serve("e1", shared...)
	for _, step := range []struct {
		name     string
		after    time.Duration
		etag     string // of a new directory
		warnings int
	}{
		{name: "new directory", warnings: 1},
		{name: "unchanged", after: time.Minute},
		{name: "just before the limit", after: warnEvery - time.Minute - time.Second},
		{name: "at the limit", after: time.Second, warnings: 1},
		{name: "unchanged again", after: time.Minute},
		{name: "new directory, same projects", after: time.Minute, etag: "e1b", warnings: 1},
		{name: "limit restarted", after: warnEvery - time.Second},
	} {
		clock = clock.Add(step.after)
		if step.etag != "" {
			serve(step.etag, shared...)
		}
		teams := sync(step.name, step.warnings)
		expect(step.name, teams, map[string][]string{"alice": {"prj_a"}, "bob": {"prj_b"}, "carol": {}})
		if want := `projects="prj_x (teams a, b, c); prj_y (teams a, c)"`; step.warnings > 0 && !strings.Contains(logs.String(), want) {
			t.Errorf("%s: log %q lacks %q", step.name, &logs, want)
		}
	}

	// The list changes although Hive's ETag does not.
	if err := st.ReplaceTeamDirectory(ctx, "e1b", []domain.Team{
		{ID: "id-a", Slug: "a", Projects: []domain.TeamProject{{ID: "prj_x", Name: "prj_x", LeadAgentIDs: []string{}}}},
		{ID: "id-b", Slug: "b", Projects: []domain.TeamProject{{ID: "prj_x", Name: "prj_x", LeadAgentIDs: []string{}}}},
	}, clock); err != nil {
		t.Fatal(err)
	}
	sync("changed list", 1)
	sync("changed list, unchanged", 0)

	serve("e2", team("a", "alice", "prj_a"), team("b", "bob", "prj_x", "prj_b"), team("c", "carol", "prj_y"))
	expect("corrected", sync("corrected", 0), map[string][]string{"alice": {"prj_a"}, "bob": {"prj_b", "prj_x"}, "carol": {"prj_y"}})
}

// A project that one team lists more than once still belongs to that team, and
// the warning about it is limited while the directory stays the same.
func TestSyncRepeatedProject(t *testing.T) {
	ctx := t.Context()
	project := func(id, name string) *hivev1.DirectoryProject { return &hivev1.DirectoryProject{Id: id, Name: name} }
	etag, body := "", ""
	serve := func(tag string, projects ...*hivev1.DirectoryProject) {
		etag, body = tag, marshal(t, &hivev1.TeamDirectory{Etag: tag, Teams: []*hivev1.DirectoryTeam{
			{Id: "t1", Slug: "a", Projects: projects}, {Id: "t2", Slug: "b", Projects: []*hivev1.DirectoryProject{project("prj_b", "B")}},
		}})
	}
	s, st, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"`+etag+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, body)
	})
	var logs bytes.Buffer
	s.logger = log.New(&logs)
	now := time.Now()
	s.now = func() time.Time { return now }
	sync := func(step string, warnings int) {
		t.Helper()
		logs.Reset()
		if err := s.Sync(ctx); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := strings.Count(logs.String(), "WARN"); got != warnings {
			t.Errorf("%s: %d warnings, want %d: %s", step, got, warnings, &logs)
		}
		if want := `projects="prj_x (team a)"`; warnings > 0 && !strings.Contains(logs.String(), want) {
			t.Errorf("%s: log %q lacks %q", step, &logs, want)
		}
		dir, err := st.GetTeamDirectory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []domain.TeamProject
		for _, team := range dir.Teams {
			got = append(got, team.Projects...)
		}
		if want := []domain.TeamProject{{ID: "prj_x", Name: "X", LeadAgentIDs: []string{}}, {ID: "prj_b", Name: "B", LeadAgentIDs: []string{}}}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: projects = %v, want %v", step, got, want)
		}
	}

	x := project("prj_x", "X")
	serve("e1", x, project("prj_x", "Other"), x)
	sync("new directory", 1)
	now = now.Add(warnEvery - time.Second)
	sync("unchanged", 0)
	now = now.Add(time.Second)
	sync("unchanged after warnEvery", 1)
	sync("unchanged again", 0)
	serve("e2", x, x)
	sync("changed directory", 1)
	serve("e3", x)
	sync("corrected", 0)
	now = now.Add(warnEvery)
	sync("still corrected", 0)
}
