package policy

import (
	"errors"
	"slices"
	"sync"

	"github.com/Work-Fort/Combine/internal/domain"
)

// This file decides about grants for the Leads of a repository's project
// (scopeLead). Unlike membership of a team, this is never taken from the synced
// copy of the teams: Hive is asked when a decision depends on it. So the answer has
// three values, and "unknown" is never turned into "no" without saying so.

// scopeLead stands for the repositories of the projects that the caller is a Lead
// of now. It is reserved: neither a literal nor a pattern. No repository can have
// this name, because of the colon.
const scopeLead = "self:lead"

// isCallerScope reports whether a repository pattern depends on who asks.
func isCallerScope(pattern string) bool { return pattern == scopeSelf || pattern == scopeLead }

// leadOnly reports whether a grant with these scopes is only for Leads.
func leadOnly(scopes ...map[string]string) bool {
	return slices.ContainsFunc(scopes, func(s map[string]string) bool { return s[scopeRepo] == scopeLead })
}

// answer is the result of a check that can fail to find out.
type answer int

const (
	no answer = iota
	yes
	unknown
)

// leadCheck asks Hive for the Leads at most once. Like Repos, it must not outlive
// a request.
type leadCheck struct {
	// configured is false if there is no Hive. Then nobody is a Lead.
	configured bool
	ask        func() (domain.ProjectLeads, error)
}

func newLeadCheck(r *Repos, b Bootstrap) *leadCheck {
	return &leadCheck{configured: b.HiveTeams, ask: sync.OnceValues(func() (domain.ProjectLeads, error) {
		if b.Leads == nil {
			return domain.ProjectLeads{}, domain.ErrProjectLeadsUnavailable
		}
		return b.Leads.CurrentProjectLeads(r.ctx)
	})}
}

// withLeads returns a copy of p that asks l who is a Lead.
func (p *Policy) withLeads(l *leadCheck) *Policy {
	if p == nil {
		return nil
	}
	cp := *p
	cp.leads = l
	return &cp
}

// isLead reports whether c is a Lead of the project of t. Only a verified agent
// can be: neither a name nor an owner that a service names counts.
func (p *Policy) isLead(c Caller, capability string, t target) answer {
	if c.exact || c.Principal.Kind != domain.PrincipalAgent || c.Principal.ID == "" || p.leads == nil || !p.leads.configured {
		return no
	}
	var projects []string
	switch {
	case capability == CapRepoCreate && t.project != "":
		projects = []string{t.project}
	case capability == CapRepoCreate && t.team != "":
		return no // the project is new, so it has no Leads yet
	case capability == CapRepoCreate:
		projects = p.teams.ProjectsOf(c.Principal)
	case t.mode == modeAnywhere:
		projects = p.repos.linkedProjects()
	default:
		id, err := p.repos.lookUpProject(t.repo)
		if err != nil {
			return unknown
		}
		if id != "" {
			projects = []string{id}
		}
	}
	if len(projects) == 0 {
		return no
	}
	leads, err := p.leads.ask()
	if err != nil {
		return unknown
	}
	if slices.ContainsFunc(projects, func(id string) bool { return leads.Has(c.Principal, id) }) {
		return yes
	}
	return no
}

// Decide is Allows, but it tells apart a refusal from not knowing. If nothing else
// allows the call and Hive can't say whether c is a Lead, it returns false and
// domain.ErrProjectLeadsUnavailable.
//
// Rules only ever give rights, so an unknown Lead check doesn't matter when another
// grant allows the call.
func (p *Policy) Decide(c Caller, capability, repo, branch string) (bool, error) {
	return p.decide(c, capability, target{repo: repo, branch: branch}).result()
}

// DecideRef is AllowsRef in the way of Decide.
func (p *Policy) DecideRef(c Caller, repo, ref string) (bool, error) {
	return p.decide(c, capRepoWrite, refTarget(repo, ref)).result()
}

func (a answer) result() (bool, error) {
	if a == unknown {
		return false, domain.ErrProjectLeadsUnavailable
	}
	return a == yes, nil
}

// errNoRepo reports whether err means that there is no such repository.
func errNoRepo(err error) bool {
	return errors.Is(err, domain.ErrRepoNotFound) || errors.Is(err, domain.ErrNotFound)
}
