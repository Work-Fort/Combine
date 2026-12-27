package testports

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/principal"
)

// policies is the real adapter of each call, which tests put into the context.
type policies struct{}

func (policies) Current(ctx context.Context) domain.Rules {
	if p := policy.ProviderFromContext(ctx); p != nil {
		return p.Current(ctx)
	}
	return policy.Snapshot{Source: policy.SourceNone}.Rules()
}

func (policies) Latest(ctx context.Context) domain.Rules {
	if p := policy.ProviderFromContext(ctx); p != nil {
		return p.Latest(ctx)
	}
	return policy.Snapshot{Source: policy.SourceNone}.Rules()
}

func (policies) In(domain.Store) domain.Policies { return policies{} }

// People connects the rules of a provider to the identities in st, as cmd does.
func People(p *policy.Provider, st domain.Store) *policy.Provider {
	return p.WithLookup(peopleLookup(st))
}

// peopleLookup connects the rules to the identities in store.
func peopleLookup(store domain.Store) policy.Lookup {
	return policy.Lookup{
		People: func(ctx context.Context, p *policy.Policy, t *policy.Teams) (*policy.People, error) {
			return principal.People(ctx, store, p, t)
		},
		Person: func(ctx context.Context, id string) (domain.Caller, error) {
			return principal.Person(ctx, store, id)
		},
		In: peopleLookup,
	}
}
