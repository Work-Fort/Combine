package hive

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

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
	if err != nil || !slices.Equal(dir.teams[0].Projects, []domain.TeamProject{{ID: "prj_1", Name: "Pong"}, {ID: "prj_2", Name: "Pong"}}) {
		t.Fatalf("directory = %+v, %v", dir, err)
	}
	shared := marshal(t, &hivev1.TeamDirectory{Etag: "e", Teams: []*hivev1.DirectoryTeam{
		{Id: "t1", Slug: "a", Projects: project("prj_1")}, {Id: "t2", Slug: "b", Projects: project("prj_1")},
	}})
	for name, body := range map[string]string{
		"no ID": directoryJSON(t, "e", project("")), "padded ID": directoryJSON(t, "e", project(" prj_1")),
		"twice": directoryJSON(t, "e", project("prj_1", "prj_1")), "two owners": shared,
	} {
		if _, err := parseDirectory([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The sync logs this error, so it must name the project and both teams.
	if _, err := parseDirectory([]byte(shared)); err == nil || !strings.Contains(err.Error(), `"prj_1", listed by teams "a" and "b"`) {
		t.Errorf("two owners: %v", err)
	}
}
