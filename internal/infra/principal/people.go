package principal

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// Lookup connects the rules to the identities in store.
func Lookup(store domain.Store) policy.Lookup {
	return policy.Lookup{
		People: func(ctx context.Context, p *policy.Policy, t *policy.Teams) (*policy.People, error) {
			return People(ctx, store, p, t)
		},
		Person: func(ctx context.Context, id string) (domain.Caller, error) { return Person(ctx, store, id) },
		In:     Lookup,
	}
}

// People returns everyone Combine knows as they would call it with their
// strongest credential: a person signed in, an agent with its certificate. These
// are the stored identities and the members of Hive's teams.
//
// Their names are usernames, or IDs where a username would be ambiguous. The
// OIDC groups of people are not known.
func People(ctx context.Context, store domain.IdentityStore, pol *policy.Policy, teams *policy.Teams) (*policy.People, error) {
	stored, err := store.ListIdentities(ctx)
	if err != nil {
		return nil, err
	}
	dir, _ := teams.Directory()

	ids := make(map[string]bool, len(stored))
	taken := make(map[string]bool, 2*len(stored))
	for _, ident := range stored {
		ids[ident.ID], taken[ident.ID], taken[ident.Username] = true, true, true
	}
	memberIDs := map[string]bool{}
	for _, team := range dir.Teams {
		for _, m := range team.Members {
			memberIDs[m.ID] = true
		}
	}

	list := make([]policy.Candidate, 0, len(stored))
	aliases := make(map[string]policy.Caller, len(stored))
	certificates := map[string]bool{} // the names of stored agents
	for _, ident := range stored {
		c := policy.Caller{Subject: ident.ID, Username: ident.Username, NameVouched: ownName(ident)}
		if !c.NameVouched && (ids[c.Username] || memberIDs[c.Username]) {
			c.Username = "" // the ID of someone else
		}
		c.Human = policy.MayBePerson(ident) && !teams.HasAgent(ident.ID)
		switch {
		case c.Human:
			c.Principal = domain.Principal{Kind: domain.PrincipalUser, ID: ident.ID}
		case ident.Type == domain.IdentityTypeAgent && !teams.HasAgent(ident.ID) && teams.HasAgent(ident.Username):
			// An agent that also signs in through OIDC: its certificate has the name.
			c.Principal = domain.Principal{Kind: domain.PrincipalAgent, ID: ident.Username}
		default:
			c.Principal = domain.Principal{Kind: domain.PrincipalAgent, ID: ident.ID}
		}
		name := c.Username
		if !policy.NamesOne(name) {
			name = ident.ID
		}
		if ident.Type == domain.IdentityTypeAgent {
			certificates[ident.Username] = true
		}
		list = append(list, policy.Candidate{Name: name, Caller: c})
		aliases[ident.ID] = c
	}

	named := pol.Names()
	for _, team := range dir.Teams {
		for _, m := range team.Members {
			if _, done := aliases[m.ID]; done || m.Kind == domain.PrincipalAgent && certificates[m.ID] {
				continue
			}
			c := policy.Caller{Subject: m.ID, Principal: m.Principal, Human: m.Kind == domain.PrincipalUser}
			name := m.ID
			if !c.Human {
				c.Username, c.NameVouched = m.ID, true
			} else if u := m.Username; policy.NamesOne(u) && !taken[u] && !memberIDs[u] && !named[u] {
				// Only shown. It matches nothing until this person signs in.
				name, taken[u] = u, true
			}
			list = append(list, policy.Candidate{Name: name, Caller: c})
			aliases[m.ID] = c
		}
	}
	return policy.NewPeople(list, aliases), nil
}
