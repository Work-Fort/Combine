package policy

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func asked(r domain.Rules, c domain.Caller) map[string]bool {
	return map[string]bool{
		"Allows":        r.Allows(c, "repo:read", "app", ""),
		"MayCreateFor":  r.MayCreateFor(c, "app", "prj_1"),
		"MaySetProject": r.MaySetProject(c, "app", "prj_1"),
		"MayCreateIn":   r.MayCreateIn(c, "app", "t1", ""),
		"MayDelegate":   r.MayDelegate(c, domain.CapDelegateRepoCreate, "t1"),

		"MayDelegateSomewhere": r.MayDelegateSomewhere(c, domain.CapDelegateRepoCreate),
	}
}

// Neither a server without a policy nor one that can't read it allows the core
// anything, and only the first counts as one without a policy.
func TestRules_NothingWithoutPolicy(t *testing.T) {
	lead := domain.Caller{Subject: "lead", Username: "lead", NameTrust: domain.NameVouched, AuthMethod: "mtls", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "lead"}}
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{{
		ID: "t1", Slug: "eng", Members: []domain.TeamMember{{Principal: lead.Principal}}, Projects: []domain.TeamProject{{ID: "prj_1"}},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	none := NewProvider(st, nil, Bootstrap{HiveTeams: true})
	for what, ok := range asked(none.Current(t.Context()), lead) {
		if ok {
			t.Errorf("%s without a policy", what)
		}
	}
	if none.Snapshot(t.Context()).Policy != nil {
		t.Error("a server without a policy has one")
	}

	st.Close()
	broken := NewProvider(st, nil, Bootstrap{HiveTeams: true})
	for what, ok := range asked(broken.Latest(t.Context()), lead) {
		if ok {
			t.Errorf("%s when the policy can't be read", what)
		}
	}
	if broken.Snapshot(t.Context()).Policy == nil {
		t.Error("a policy that can't be read counts as none, which opens the older access")
	}
}

// A username that belongs to somebody else never counts.
func TestRules_ForeignName(t *testing.T) {
	pol, err := Parse([]byte(`{"combine": [{"repo": "*", "principals": ["alice"], "capabilities": ["repo:read"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r := Snapshot{Policy: pol}.Rules()
	for trust, want := range map[domain.NameTrust]bool{domain.NameClaimed: true, domain.NameVouched: true, domain.NameForeign: false} {
		if got := r.Allows(domain.Caller{Subject: "sub-9", Username: "alice", NameTrust: trust}, "repo:read", "app", ""); got != want {
			t.Errorf("name %q: %t", trust, got)
		}
	}
	if _, err := r.Audience(t.Context(), domain.NewRepo{Name: "app", TeamID: "t1"}); !errors.Is(err, errNoLookup) {
		t.Errorf("audience without a lookup: %v", err)
	}
	if _, err := r.Person(t.Context(), "sub-9"); !errors.Is(err, errNoLookup) {
		t.Errorf("person without a lookup: %v", err)
	}
}
