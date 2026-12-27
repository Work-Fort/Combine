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

// People connects the rules of a provider to the identities in st, as cmd does.
func People(p *policy.Provider, st domain.Store) *policy.Provider {
	return p.WithLookup(policy.Lookup{
		People: func(ctx context.Context, pol *policy.Policy, t *policy.Teams) (*policy.People, error) {
			return principal.People(ctx, st, pol, t)
		},
		Person: func(ctx context.Context, id string) (domain.Caller, error) {
			return principal.Person(ctx, st, id)
		},
	})
}
