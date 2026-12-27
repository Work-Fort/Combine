package delegation_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

const (
	issuer  = "https://id.example.test/"
	denied  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	invalid = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	gone    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE

	human = commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN
	bot   = commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_AGENT
)

var flow = domain.Caller{Subject: "flow", Username: "flow", AuthMethod: "mtls", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "flow"}}

// merge stands for the actions on work items, whose routes come later.
var merge = delegation.Operation{
	Permission: policy.CapDelegateRepoCreate, Context: delegation.WorkflowContext,
	May: func(g *delegation.Grant) bool { return g.Rules.Allows(g.Actor, "pr:merge", g.Target, "") },
}

type agents map[string]delegation.Agent

func (a agents) Agent(_ context.Context, id string) (delegation.Agent, error) {
	if id == "agt-broken" {
		return delegation.Agent{}, errors.New("no answer")
	}
	if found, ok := a[id]; ok {
		return found, nil
	}
	return delegation.Agent{}, domain.ErrNotFound
}

func member(kind, id string) domain.TeamMember {
	return domain.TeamMember{Principal: domain.Principal{Kind: kind, ID: id}, Username: "name-of-" + id}
}

func newGate(t *testing.T, change func(*delegation.Config)) (*delegation.Gate, domain.Store) {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	team := domain.Team{ID: "tm_a", Slug: "a", Projects: []domain.TeamProject{{ID: "prj-1"}, {ID: "prj-2"}}, Members: []domain.TeamMember{
		member(domain.PrincipalUser, "person-1"), member(domain.PrincipalUser, "person-2"), member(domain.PrincipalUser, "both"),
	}}
	for _, id := range []string{"agt-1", "agt-off", "agt-moved", "agt-broken", "agt-unknown", "agt-idle", "both"} {
		team.Members = append(team.Members, member(domain.PrincipalAgent, id))
	}
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{team}, time.Now()); err != nil {
		t.Fatal(err)
	}
	p, err := policy.Parse([]byte(fmt.Sprintf(`{"combine": [
		{"principals": ["flow"], "grants": [{"permission": "combine:%s", "scope": {"team": "tm_a"}}]},
		{"repo": "orbit", "principals": ["person-1", "agt-1", "agt-off", "agt-moved", "agt-broken", "agt-unknown", "both", "flow"], "capabilities": ["pr:merge"]}]}`,
		policy.CapDelegateRepoCreate)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(t.Context(), st, p, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	cfg := delegation.Config{
		Policies: testports.People(policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true}), st), Store: st, Issuer: issuer,
		Agents: agents{
			"agt-1": {ID: "agt-1", Enabled: true, ProjectID: "prj-1"}, "agt-off": {ID: "agt-off", ProjectID: "prj-1"},
			"agt-moved": {ID: "agt-moved", Enabled: true, ProjectID: "prj-2"}, "agt-idle": {ID: "agt-idle", Enabled: true, ProjectID: "prj-1"},
			"both": {ID: "both", Enabled: true, ProjectID: "prj-1"}, "person-1": {ID: "person-1", Enabled: true, ProjectID: "prj-1"},
		},
	}
	if change != nil {
		change(&cfg)
	}
	return delegation.NewGate(cfg), st
}

func action(kind commonv1.ActingPrincipalKind, iss, subject string) *commonv1.WorkflowActionContext {
	return &commonv1.WorkflowActionContext{
		ActorIssuer: iss, ActorSubject: subject, ActorKind: kind, TeamId: "tm_a", InstanceId: "i", WorkItemId: "w", ActionId: "x", PolicyRevision: 3,
		Target: &commonv1.WorkflowActionTarget{Provider: "combine", RepoId: "1", BaseRef: "main", ExpectedHeadSha: "abc"},
	}
}

func act(t *testing.T, g *delegation.Gate, c *commonv1.WorkflowActionContext) (*delegation.Grant, commonv1.ProvisioningErrorCode) {
	t.Helper()
	claim, refused := delegation.Workflow(c)
	if refused != nil {
		return nil, refused.Code
	}
	grant, refused := g.Authorize(t.Context(), flow, delegation.Request{Operation: merge, Claim: claim, ProjectID: "prj-1", Target: "orbit"})
	if refused != nil {
		return nil, refused.Code
	}
	return grant, 0
}

func TestWorkflowActors(t *testing.T) {
	agentIssuer := delegation.AgentIssuer
	for name, c := range map[string]struct {
		kind    commonv1.ActingPrincipalKind
		issuer  string
		subject string
		want    commonv1.ProvisioningErrorCode
	}{
		"person":                       {human, issuer, "person-1", 0},
		"person without the right":     {human, issuer, "person-2", denied},
		"unknown person":               {human, issuer, "person-9", denied},
		"person by username":           {human, issuer, "name-of-person-1", denied},
		"issuer without its slash":     {human, "https://id.example.test", "person-1", denied},
		"person, issuer of agents":     {human, agentIssuer, "person-1", denied},
		"agent as a person":            {human, issuer, "agt-1", denied},
		"person and agent, as person":  {human, issuer, "both", denied},
		"agent":                        {bot, agentIssuer, "agt-1", 0},
		"agent, issuer of people":      {bot, issuer, "agt-1", denied},
		"agent, issuer in upper case":  {bot, "URN:workfort:hive:agents", "agt-1", denied},
		"agent, issuer with a slash":   {bot, agentIssuer + "/", "agt-1", denied},
		"agent by name":                {bot, agentIssuer, "name-of-agt-1", denied},
		"agent without the right":      {bot, agentIssuer, "agt-idle", denied},
		"disabled agent":               {bot, agentIssuer, "agt-off", denied},
		"agent of another project now": {bot, agentIssuer, "agt-moved", denied},
		"agent unknown to Hive":        {bot, agentIssuer, "agt-unknown", denied},
		"Hive doesn't answer":          {bot, agentIssuer, "agt-broken", gone},
		"person as an agent":           {bot, agentIssuer, "person-1", denied},
		"person and agent, as agent":   {bot, agentIssuer, "both", denied},
		"no kind":                      {0, issuer, "person-1", invalid},
		"unknown kind":                 {9, issuer, "person-1", invalid},
		"no subject":                   {human, issuer, " ", invalid},
	} {
		t.Run(name, func(t *testing.T) {
			g, st := newGate(t, nil)
			grant, got := act(t, g, action(c.kind, c.issuer, c.subject))
			if got != c.want {
				t.Fatalf("code = %s, want %s", got, c.want)
			}
			audit, err := st.ListDelegationAudit(t.Context(), 10)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == invalid {
				if len(audit) != 0 {
					t.Errorf("audit = %+v", audit)
				}
				return
			}
			if len(audit) != 1 || audit[0].CallerID != "flow" || audit[0].ActorSubject != c.subject || audit[0].ActorIssuer != c.issuer ||
				audit[0].WorkItemID != "w" || audit[0].PolicyRevision != 3 || (audit[0].Result == domain.DelegationAllowed) != (c.want == 0) {
				t.Errorf("audit = %+v", audit)
			}
			if grant != nil && (grant.Actor.Principal != grant.Claim.Actor || grant.Actor.IsHuman() != (c.kind == human)) {
				t.Errorf("actor = %+v", grant.Actor)
			}
		})
	}
}

func TestGateRefusesWhatItCannotCheck(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*delegation.Config)
		action *commonv1.WorkflowActionContext
	}{
		"no agent lookup":         {func(c *delegation.Config) { c.Agents = nil }, action(bot, delegation.AgentIssuer, "agt-1")},
		"no issuer":               {func(c *delegation.Config) { c.Issuer = "" }, action(human, issuer, "person-1")},
		"issuer that agents have": {func(c *delegation.Config) { c.Issuer = delegation.AgentIssuer }, action(human, delegation.AgentIssuer, "person-1")},
	} {
		g, _ := newGate(t, c.change)
		if _, got := act(t, g, c.action); got != denied {
			t.Errorf("%s: %s", name, got)
		}
	}

	// A context of another kind, even if it is valid.
	g, _ := newGate(t, nil)
	claim, refused := delegation.Preview(&commonv1.DelegatedPreviewContext{ActorIssuer: issuer, ActorSubject: "person-1", TeamId: "tm_a"})
	if refused != nil {
		t.Fatal(refused)
	}
	if _, err := g.Authorize(t.Context(), flow, delegation.Request{Operation: delegation.CreateRepo, Claim: claim, Target: "orbit"}); err == nil || err.Code != invalid {
		t.Errorf("a preview context for a change: %v", err)
	}
	for name, clear := range map[string]func(*commonv1.DelegatedExecutionContext){
		"plan": func(c *commonv1.DelegatedExecutionContext) { c.PlanId = "" }, "run": func(c *commonv1.DelegatedExecutionContext) { c.RunId = "" },
		"step": func(c *commonv1.DelegatedExecutionContext) { c.StepId = "" }, "team": func(c *commonv1.DelegatedExecutionContext) { c.TeamId = "" },
	} {
		c := &commonv1.DelegatedExecutionContext{ActorIssuer: issuer, ActorSubject: "person-1", TeamId: "tm_a", PlanId: "p", RunId: "r", StepId: "s"}
		clear(c)
		if _, err := delegation.Execution(c); err == nil || err.Code != invalid {
			t.Errorf("no %s: %v", name, err)
		}
	}
}

// brokenAudit can't record anything.
type brokenAudit struct{ domain.Store }

func (brokenAudit) CreateDelegationAudit(context.Context, *domain.DelegationAudit) error {
	return errors.New("disk full")
}

func TestNothingHappensWithoutARecord(t *testing.T) {
	g, _ := newGate(t, func(c *delegation.Config) { c.Store = brokenAudit{c.Store} })
	if _, got := act(t, g, action(human, issuer, "person-1")); got != gone {
		t.Errorf("code = %s", got)
	}
}
