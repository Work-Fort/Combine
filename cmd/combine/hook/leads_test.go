package hook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

type fakeLeads struct{ err error }

func (f *fakeLeads) CurrentProjectLeads(context.Context) (domain.ProjectLeads, error) {
	return domain.NewProjectLeads([]domain.Team{{Members: []domain.TeamMember{
		{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "lead"}}, {Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "sibling"}},
	}, Projects: []domain.TeamProject{
		{ID: "prj_1", LeadAgentIDs: []string{"lead"}}, {ID: "prj_2", LeadAgentIDs: []string{"sibling"}},
	}}}), f.err
}

// Under "lead approves", a push to main needs exactly one proof of who pushes.
func TestPreReceiveLeadCeiling(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, dir, hive := t.Context(), t.TempDir(), &fakeLeads{}
	be := backend.New(ctx, st, backend.BackendConfig{DataDir: dir, RepoDir: filepath.Join(dir, "repos"), ProjectLeads: hive}, log.New(io.Discard))
	for name, project := range map[string]string{"app": "prj_1", "free": ""} {
		repo := &domain.Repo{Name: name, ProjectID: project, UpstreamURL: "https://git.example.test/a/b"}
		if err := st.CreateRepo(ctx, repo); err != nil {
			t.Fatal(err)
		}
		if repo, err = st.GetRepoByName(ctx, name); err != nil {
			t.Fatal(err)
		}
		if err := st.SetMergeCeiling(ctx, domain.MergeCeilingChange{RepoID: repo.ID, Ceiling: domain.MergeCeilingLead, At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	mainRef := []hooks.HookArg{{RefName: "refs/heads/main"}}
	mixed := []hooks.HookArg{{RefName: "refs/tags/v1"}, {RefName: "refs/heads/main"}}
	refused := domain.ErrMergeCeiling
	for name, c := range map[string]struct {
		person, agent, principal, repo string
		args                           []hooks.HookArg
		down                           bool
		want                           error
	}{
		"Lead":                         {"", "lead", "lead", "app", mainRef, false, nil},
		"Lead, mixed":                  {"", "lead", "lead", "app", mixed, false, nil},
		"person":                       {"true", "", "", "app", mainRef, false, nil},
		"person, unlinked":             {"true", "", "", "free", mainRef, false, nil},
		"Lead, unlinked":               {"", "lead", "lead", "free", mainRef, false, refused},
		"sibling":                      {"", "sibling", "sibling", "app", mainRef, false, refused},
		"sibling, mixed":               {"", "sibling", "sibling", "app", mixed, false, refused},
		"no marker":                    {"", "", "lead", "app", mainRef, false, refused},
		"both markers":                 {"true", "lead", "lead", "app", mainRef, false, refused},
		"marker of another agent":      {"", "lead", "sibling", "app", mainRef, false, refused},
		"person marker with an agent":  {"true", "", "lead", "app", mainRef, false, refused},
		"Lead, Hive down":              {"", "lead", "lead", "app", mainRef, true, domain.ErrProjectLeadsUnavailable},
		"Lead, Hive down, mixed":       {"", "lead", "lead", "app", mixed, true, domain.ErrProjectLeadsUnavailable},
		"person, Hive down":            {"true", "", "", "app", mainRef, true, nil},
		"sibling, a tag and Hive down": {"", "sibling", "sibling", "app", mixed[:1], true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(domain.HookPersonEnv, c.person)
			t.Setenv(domain.HookAgentEnv, c.agent)
			kind := ""
			if c.principal != "" {
				kind = domain.PrincipalAgent
			}
			t.Setenv("COMBINE_AUTH_PRINCIPAL_KIND", kind)
			t.Setenv("COMBINE_AUTH_PRINCIPAL_ID", c.principal)
			hive.err = nil
			if c.down {
				hive.err = domain.ErrProjectLeadsUnavailable
			}
			var out bytes.Buffer
			err := enforceMergeCeiling(ctx, be, c.repo, c.args, &out)
			if !errors.Is(err, c.want) || c.want == nil && err != nil {
				t.Errorf("push = %v, want %v", err, c.want)
			}
			if c.want != nil && !strings.Contains(out.String(), "merge policy: cannot push refs/heads/main") {
				t.Errorf("the pusher is told %q", &out)
			}
		})
	}
}
