package principal

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

type identities struct {
	domain.IdentityStore
	list []*domain.Identity
}

func (s identities) ListIdentities(context.Context) ([]*domain.Identity, error) { return s.list, nil }

func TestPeople(t *testing.T) {
	const uuid = "0b8f3a52-3c0f-4c55-9a53-6a3f1f0f8c11"
	user := func(id, username string) domain.TeamMember {
		return domain.TeamMember{Principal: domain.Principal{Kind: "user", ID: id}, Username: username}
	}
	agent := func(id string) domain.TeamMember {
		return domain.TeamMember{Principal: domain.Principal{Kind: "agent", ID: id}}
	}
	teams := policy.NewTeams(true, domain.TeamDirectory{CheckedAt: time.Now(), Teams: []domain.Team{{Slug: "eng", Members: []domain.TeamMember{
		user("sub-kaz", "kaz"), user("sub-new", "newbie"), user("sub-named", "named"), user("sub-clash", "kaz"),
		agent("robot"), agent("cert"), agent("dual"),
	}}}}, domain.TeamSyncSettings{StaleAfter: time.Hour})
	pol, err := policy.Parse([]byte(`{
		"groups": {"super_admin": ["sub-kaz", "cert"]},
		"combine": [
			{"repo": "*", "principals": ["team:eng"], "capabilities": ["repo:read"]},
			{"repo": "*", "principals": ["named", "kaz", "newbie-*", "victim", "robot"], "capabilities": ["repo:write"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	pol = pol.WithTeams(teams)
	store := identities{list: []*domain.Identity{
		{ID: "sub-kaz", Username: "kaz", Type: "user"},
		{ID: "cert", Username: "cert", Type: "user"}, // an agent with an SSH certificate
		{ID: "sub-dual", Username: "dual", Type: "agent"},
		{ID: "victim", Username: "victim", Type: "agent"},
		{ID: "sub-thief", Username: "victim", Type: "user"},
		{ID: "sub-thief2", Username: "robot", Type: "user"},
		{ID: uuid, Username: "team:eng", Type: "user"},
	}}
	people, err := People(context.Background(), store, pol, teams)
	if err != nil {
		t.Fatal(err)
	}
	eval := policy.NewEvaluator(pol, people, map[string]string{"repo": "x", "branch": "b"}, false)
	for capability, want := range map[string][]string{
		// "named" is in the policy, so the member with that username has only the ID.
		"repo:read":    {"cert", "dual", "kaz", "newbie", "robot", "sub-clash", "sub-named"},
		"repo:write":   {"kaz", "named", "newbie-*", "robot", "victim"},
		"policy:admin": {"kaz"},
	} {
		var got []string
		for _, d := range eval.WhoMay(capability, "") {
			got = append(got, d.GetPrincipal())
		}
		if !slices.Equal(got, want) {
			t.Errorf("who may %s = %q, want %q", capability, got, want)
		}
	}
	for name, want := range map[string]bool{"sub-kaz": true, "sub-new": true, "sub-thief": false, "sub-thief2": false, uuid: false} {
		if got := eval.May(name, "repo:read").GetAllowed(); got != want {
			t.Errorf("%s may read = %t, want %t", name, got, want)
		}
	}
}
