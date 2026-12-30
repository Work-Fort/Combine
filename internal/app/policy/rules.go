package policy

import (
	"context"
	"errors"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Lookup finds people for rules. Where the server starts it is connected to the
// stored identities.
type Lookup struct {
	// People returns everyone whom a policy and its teams may mean.
	People func(ctx context.Context, p *Policy, t *Teams) (*People, error)
	// Person returns a person as if they were signed in.
	Person func(ctx context.Context, id string) (domain.Caller, error)
	// In returns the same for what a transaction sees.
	In func(tx domain.Store) Lookup
}

var errNoLookup = errors.New("people can't be looked up here")

// WithLookup sets how the rules of p find people, and returns p. Without it they
// find nobody, which is an error.
func (p *Provider) WithLookup(l Lookup) *Provider {
	p.lookup = l
	return p
}

var _ domain.Policies = (*Provider)(nil)

// Current implements domain.Policies.
func (p *Provider) Current(ctx context.Context) domain.Rules {
	return rules{Snapshot: p.Snapshot(ctx), provider: p, lookup: p.lookup}
}

// Latest implements domain.Policies.
func (p *Provider) Latest(ctx context.Context) domain.Rules {
	p.Invalidate()
	return p.Current(ctx)
}

// In implements domain.Policies.
func (p *Provider) In(tx domain.Store) domain.Policies {
	b := p.bootstrap
	b.Leads = nil // needs another connection
	in := &Provider{store: tx, file: p.file, bootstrap: b}
	if p.lookup.In != nil {
		in.lookup = p.lookup.In(tx)
	}
	return in
}

// Rules returns s as the core sees it. It can't look people up.
func (s Snapshot) Rules() domain.Rules { return rules{Snapshot: s} }

// rules answers for a snapshot. Policy and Teams may be nil, and then deny.
type rules struct {
	Snapshot
	provider *Provider
	lookup   Lookup
}

func (r rules) Allows(c domain.Caller, capability, repo, branch string) bool {
	return r.Policy.Allows(CallerOf(c), capability, repo, branch)
}

func (r rules) MayCreateFor(c domain.Caller, repo, projectID string) bool {
	return r.Policy.MayCreateFor(CallerOf(c), repo, projectID)
}

func (r rules) MaySetProject(c domain.Caller, repo, projectID string) bool {
	return r.Policy.MaySetProject(CallerOf(c), repo, projectID)
}

func (r rules) MayCreateIn(c domain.Caller, repo, teamID, projectID string) bool {
	return r.Policy.MayCreateIn(CallerOf(c), repo, teamID, projectID)
}

func (r rules) MayDelegate(c domain.Caller, capability, teamID string) bool {
	// Without a policy everything is allowed elsewhere, but never this.
	return r.Policy != nil && ScopeAllows(c.Scopes, capability) &&
		r.Policy.MayDelegate(CallerOf(c), capability, teamID)
}

func (r rules) MayDelegateSomewhere(c domain.Caller, capability string) bool {
	return r.Policy.MayDelegateSomewhere(CallerOf(c), capability)
}

func (r rules) CanDelegate(c domain.Caller, capability string) bool {
	return r.Policy != nil && actsForOthers(CallerOf(c), capability)
}

func (r rules) HasAgent(id string) bool              { return r.Policy.HasAgent(id) }
func (r rules) Kinds(id string) (person, agent bool) { return r.Teams.Kinds(id) }
func (r rules) HasTeam(teamID string) bool           { return r.Teams.HasTeam(teamID) }
func (r rules) HasMember(teamID string, who domain.Principal) bool {
	return r.Teams.HasMember(teamID, who)
}
func (r rules) HasProject(projectID string) bool           { return r.Teams.HasProject(projectID) }
func (r rules) Owner(projectID string) domain.ProjectOwner { return r.Teams.Owner(projectID) }
func (r rules) OwnsProject(who domain.Principal, projectID string) bool {
	return r.Teams.OwnsProject(who, projectID)
}
func (r rules) ProjectsOf(who domain.Principal) []string { return r.Teams.ProjectsOf(who) }

func (r rules) Person(ctx context.Context, id string) (domain.Caller, error) {
	if r.lookup.Person == nil {
		return domain.Caller{}, errNoLookup
	}
	return r.lookup.Person(WithProviderContext(ctx, r.provider), id)
}

func (r rules) Audience(ctx context.Context, n domain.NewRepo) (domain.RepoAudience, error) {
	if r.lookup.People == nil || r.Policy == nil {
		return nil, errNoLookup
	}
	pol := r.Policy.Planned(n.Name, n.TeamID, n.ProjectID, n.Agents)
	people, err := r.lookup.People(ctx, pol, pol.Teams())
	if err != nil {
		return nil, err
	}
	return pol.Audience(people, n.Name, n.TeamID), nil
}
