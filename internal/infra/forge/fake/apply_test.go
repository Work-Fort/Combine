package fake_test

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

func TestApplyConformance(t *testing.T) {
	forgetest.RunApply(t, forgetest.ApplyHarness{
		New: func(_ *testing.T, live domain.ForgeLiveState) forgetest.ApplyForge {
			f := fake.New()
			f.PutLive(live)
			return f
		},
		Upstream: domain.ForgeUpstreamIdentity{Forge: fake.Kind, RepoID: "1", Ref: repo},
	})
}

// Both ports of the fake show the same repository.
func TestApplySharesTheRepository(t *testing.T) {
	f := fake.New()
	f.Put(repo, forgetest.FixtureSettings(), forgetest.FixtureRules())
	live, err := f.ReadForgeLive(t.Context(), repo)
	if err != nil || len(live.Rules) != 2 || live.Rules[0].ID == "" || live.Rules[0].Ownership != domain.ForgeRuleRepoOwned {
		t.Fatalf("live = %+v, %v", live, err)
	}
	f.ChangeLive(repo, func(l *domain.ForgeLiveState) { l.Rules = l.Rules[:1] })
	if rules, err := f.ListBranchRules(t.Context(), repo); err != nil || len(rules) != 1 {
		t.Errorf("rules = %+v, %v; want the one that is left", rules, err)
	}
	if err := f.ApplyBranchRules(t.Context(), repo, forgetest.FixtureRules()); err != nil {
		t.Fatal(err)
	}
	if live, err := f.ReadForgeLive(t.Context(), repo); err != nil || len(live.Rules) != 2 {
		t.Errorf("live = %+v, %v; want both rules", live, err)
	}
}

func TestApplyReadOnly(t *testing.T) {
	f := fake.New(fake.WithCapabilities(domain.ForgeCapabilities{ReadSettings: true, ReadBranchRules: true}))
	f.Put(repo, forgetest.FixtureSettings(), nil)
	err := f.WriteForgeOperation(t.Context(), domain.ForgeUpstreamIdentity{Forge: fake.Kind, Ref: repo}, domain.ForgeApplyOperation{Kind: domain.ForgeApplyUpdateSettings})
	if !errors.Is(err, domain.ErrUnsupported) || !errors.Is(err, domain.ErrForgeWriteRejected) {
		t.Errorf("a write = %v, want ErrUnsupported and ErrForgeWriteRejected", err)
	}
}
