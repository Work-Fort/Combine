package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ruledForge has one passed check, and rules that may not be readable.
type ruledForge struct {
	domain.Forge
	domain.ForgeCI
	rules []domain.ForgeBranchRule
	err   error
}

func (f ruledForge) ListBranchRules(context.Context, domain.ForgeRepoRef) ([]domain.ForgeBranchRule, error) {
	return f.rules, f.err
}

func (f ruledForge) ListChecks(context.Context, domain.ForgeRepoRef, string) ([]domain.ForgeCheck, error) {
	return []domain.ForgeCheck{{Name: "unrelated", State: domain.ForgeCheckSuccess}}, nil
}

// A passed check doesn't prove that no required one is missing.
func TestCheckForgeChecks_UnreadableRules(t *testing.T) {
	rule := func(unknown ...string) []domain.ForgeBranchRule {
		return []domain.ForgeBranchRule{{Name: "r", Targets: []string{"main"}, Unknown: unknown}}
	}
	check := func(f ruledForge) error {
		return checkForgeChecks(t.Context(), f, domain.ForgeRepoRef{}, "main", "main", "abc")
	}
	for name, f := range map[string]ruledForge{
		"no access":     {err: domain.ErrForgeAccessDenied},
		"not supported": {err: domain.Unsupported("other", "branch rules")},
		"known in part": {rules: rule(domain.ForgeRuleRequiredStatusChecks)},
	} {
		if err := check(f); !errors.Is(err, domain.ErrChecksNeeded) || !errors.Is(err, domain.ErrMergeCeiling) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, f := range map[string]ruledForge{
		"no rules": {}, "another field is unknown": {rules: rule(domain.ForgeRuleBypassActors)},
	} {
		if err := check(f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := check(ruledForge{err: errors.New("no answer")}); err == nil {
		t.Error("a forge that doesn't answer lets it pass")
	}
}
