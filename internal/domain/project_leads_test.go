package domain

import "testing"

func TestNewProjectLeads(t *testing.T) {
	agent := func(id string) Principal { return Principal{Kind: PrincipalAgent, ID: id} }
	person := Principal{Kind: PrincipalUser, ID: "person"}
	members := func(list ...Principal) (out []TeamMember) {
		for _, p := range list {
			out = append(out, TeamMember{Principal: p})
		}
		return out
	}
	l := NewProjectLeads([]Team{
		{ID: "a", Members: members(agent("lead"), person), Projects: []TeamProject{
			{ID: "prj_1", LeadAgentIDs: []string{"gone", "elsewhere", "person", "lead"}}, {ID: "prj_both", LeadAgentIDs: []string{"lead"}},
		}},
		{ID: "b", Members: members(agent("elsewhere"), agent("lead")), Projects: []TeamProject{{ID: "prj_both", LeadAgentIDs: []string{"lead"}}}},
	})
	if !l.Has(agent("lead"), "prj_1") {
		t.Error("the Lead isn't one")
	}
	for _, who := range []Principal{agent("gone"), agent("elsewhere"), agent("person"), person, agent("")} {
		if l.Has(who, "prj_1") {
			t.Errorf("%+v is a Lead without being an agent of the team", who)
		}
	}
	if !l.HasIn(agent("lead"), "a", "prj_1") || l.HasIn(agent("lead"), "b", "prj_1") || l.HasIn(agent("lead"), "", "prj_1") || l.HasIn(agent("lead"), "a", "prj_both") {
		t.Error("a Lead is one only in the team that owns the project")
	}
	if l.Has(agent("lead"), "prj_both") {
		t.Error("a project of two teams has a Lead")
	}
}
