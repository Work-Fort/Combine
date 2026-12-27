package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

type fakeLeads struct {
	projects []domain.TeamProject
	err      error
}

func (f *fakeLeads) CurrentProjectLeads(context.Context) (domain.ProjectLeads, error) {
	team := domain.Team{Projects: f.projects}
	for _, p := range f.projects {
		for _, id := range p.LeadAgentIDs {
			team.Members = append(team.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: id}})
		}
	}
	return domain.NewProjectLeads([]domain.Team{team}), f.err
}

// robot is an agent that may merge only as a Lead of the project of orbit.
func TestLeadMergeRoutes(t *testing.T) {
	hive := &fakeLeads{}
	e := newMergePolicyEnv(t, true, hive)
	const merger = `{"id": "leads", "principals": ["*"], "grants": [{"permission": "combine:pr:merge", "scope": {"repo": "self:lead"}}]}`
	// The upstream routes also need pr:read, which every agent has here.
	const admins = `{"repo": "orbit", "principals": ["robot"], "capabilities": ["pr:read"]}, {"repo": "*", "principals": ["adm"], "capabilities": ["*"]}`
	e.want(http.StatusOK, "root", "PUT", "/policy", `{"combine": [`+merger+`,`+admins+`]}`)
	link := func(project string) {
		t.Helper()
		if err := e.st.SetRepoProject(t.Context(), e.repo.ID, project); err != nil {
			t.Fatal(err)
		}
	}
	link("prj_1")
	e.set(commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES)
	leads := func(one, two string) {
		hive.projects = []domain.TeamProject{{ID: "prj_1", LeadAgentIDs: []string{one}}, {ID: "prj_2", LeadAgentIDs: []string{two}}}
	}
	main := e.git(e.path, "rev-parse", "main")
	routes := map[string]string{
		"/repos/orbit/upstream/prs/42/merge": `{"head_sha":"` + vectorSHA + `"}`,
		"/repos/orbit/pulls/7/merge":         `{"merge_method":"merge"}`,
	}
	refused := func(when string, status int, contains string) {
		t.Helper()
		for path, body := range routes {
			if resp := e.want(status, "robot", "POST", path, body); !strings.Contains(resp, contains) {
				t.Errorf("%s: %s = %s, want %q", when, path, resp, contains)
			}
		}
		e.wantNothingMerged(main)
	}

	leads("other", "robot")
	refused("sibling Lead", http.StatusForbidden, "")
	leads("robot", "")
	link("")
	refused("unlinked", http.StatusForbidden, "")
	link("prj_1")
	hive.err = errors.New("down")
	refused("Hive down", http.StatusServiceUnavailable, `"code":"unavailable"`)
	hive.err = nil

	// With the right to merge from another rule, the merge policy still refuses.
	const everything = `{"repo": "*", "principals": ["robot"], "capabilities": ["*"]}`
	e.want(http.StatusOK, "root", "PUT", "/policy", `{"combine": [`+everything+`,`+admins+`]}`)
	leads("other", "robot")
	refused("sibling Lead with every right", http.StatusForbidden, `"code":"merge_policy_denied"`)
	leads("robot", "")
	link("")
	refused("unlinked, every right", http.StatusForbidden, `"code":"merge_policy_denied"`)
	link("prj_1")
	hive.err = errors.New("down")
	refused("Hive down, every right", http.StatusServiceUnavailable, `"code":"unavailable"`)
	if resp := e.want(http.StatusServiceUnavailable, "robot", "POST", "/repos/orbit/upstream/publish", `{"branch":"main"}`); !strings.Contains(resp, `"code":"unavailable"`) {
		t.Errorf("publish while Hive is down = %s", resp)
	}
	hive.err = nil
	for _, url := range []string{"", "https://github.com/acme/other"} {
		if resp := e.want(http.StatusForbidden, "robot", "PATCH", "/repos/orbit/upstream", `{"upstream_url":"`+url+`"}`); !strings.Contains(resp, "merge_policy_denied") {
			t.Errorf("Lead changes the upstream to %q: %s", url, resp)
		}
	}

	// The sync needs repo:admin or pr:merge. Not knowing about either isn't a no.
	for _, capability := range []string{"repo:admin", "pr:merge"} {
		e.want(http.StatusOK, "root", "PUT", "/policy", `{"combine": [{"repo": "self:lead", "principals": ["*"], "capabilities": ["`+capability+`"]},`+admins+`]}`)
		hive.err = errors.New("down")
		if resp := e.want(http.StatusServiceUnavailable, "robot", "POST", "/repos/orbit/sync", ""); !strings.Contains(resp, `"code":"unavailable"`) {
			t.Errorf("sync with %s while Hive is down = %s", capability, resp)
		}
		hive.err = nil
		leads("other", "robot")
		e.want(http.StatusForbidden, "robot", "POST", "/repos/orbit/sync", "")
		leads("robot", "")
	}

	// As a Lead, robot merges but gets no other right.
	e.want(http.StatusOK, "root", "PUT", "/policy", `{"combine": [`+merger+`,`+admins+`]}`)
	e.want(http.StatusForbidden, "robot", "POST", "/repos/orbit/upstream/publish", `{"branch":"main"}`)
	e.want(http.StatusForbidden, "robot", "PATCH", "/repos/orbit", `{"description":"x"}`)
	e.want(http.StatusOK, "robot", "POST", "/repos/orbit/upstream/prs/42/merge", routes["/repos/orbit/upstream/prs/42/merge"])
	if got := e.forge.PRMerges(orbitUpstream, 42); len(got) != 1 {
		t.Errorf("merges on the forge: %+v", got)
	}
}
