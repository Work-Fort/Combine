package backend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ruledForge has one passed check, and rules that may not be readable.
type ruledForge struct {
	domain.Forge
	domain.ForgeCI
	rules []domain.ForgeBranchRule
	err   error
	// protection has the checks of the branch protection by branch.
	protection    map[string][]string
	protectionErr error
	checks        []domain.ForgeCheck
}

func (f ruledForge) BranchProtectionChecks(_ context.Context, _ domain.ForgeRepoRef, branch string) ([]string, error) {
	return f.protection[branch], f.protectionErr
}

func (f ruledForge) ListBranchRules(context.Context, domain.ForgeRepoRef) ([]domain.ForgeBranchRule, error) {
	return f.rules, f.err
}

func (f ruledForge) ListChecks(context.Context, domain.ForgeRepoRef, string) ([]domain.ForgeCheck, error) {
	return append([]domain.ForgeCheck{{Name: "unrelated", State: domain.ForgeCheckSuccess}}, f.checks...), nil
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

		"no access to the protection": {protectionErr: domain.ErrForgeAccessDenied},
		"protection not supported":    {protectionErr: domain.Unsupported("other", "branch protection")},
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
	if err := check(ruledForge{protectionErr: errors.New("no answer")}); err == nil {
		t.Error("a forge that doesn't answer about the protection lets it pass")
	}
}

// The checks of the branch rules and of the branch protection are both required.
func TestCheckForgeChecks_BranchProtection(t *testing.T) {
	ruled := []string{"rule", "both"}
	rules := []domain.ForgeBranchRule{{Name: "r", Targets: []string{"main"}, RequiredStatusChecks: &ruled}}
	protection := map[string][]string{"main": {"legacy", "both"}}
	passed := func(names ...string) (out []domain.ForgeCheck) {
		for _, n := range names {
			out = append(out, domain.ForgeCheck{Name: n, State: domain.ForgeCheckSuccess})
		}
		return out
	}
	failed := domain.ForgeCheck{Name: "legacy", State: domain.ForgeCheckFailure}
	for name, tc := range map[string]struct {
		forge  ruledForge
		target string
		// missing is the check that the refusal names. It passes if that is empty.
		missing string
	}{
		"only the protection, missing":  {ruledForge{protection: protection, checks: passed("both")}, "main", "legacy"},
		"only the protection, failed":   {ruledForge{protection: protection, checks: append(passed("both"), failed)}, "main", "legacy"},
		"only the protection, passed":   {ruledForge{protection: protection, checks: passed("both", "legacy")}, "main", ""},
		"both, legacy missing":          {ruledForge{rules: rules, protection: protection, checks: passed("both", "rule")}, "main", "legacy"},
		"both, the one of rule missing": {ruledForge{rules: rules, protection: protection, checks: passed("both", "legacy")}, "main", "rule"},
		"both passed":                   {ruledForge{rules: rules, protection: protection, checks: passed("both", "legacy", "rule")}, "main", ""},
		"unprotected, the rules passed": {ruledForge{rules: rules, checks: passed("both", "rule")}, "main", ""},
		"another branch is protected":   {ruledForge{protection: protection}, "release/1", ""},
	} {
		err := checkForgeChecks(t.Context(), tc.forge, domain.ForgeRepoRef{}, tc.target, "main", "abc")
		if tc.missing == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if !errors.Is(err, domain.ErrChecksNeeded) || !strings.Contains(err.Error(), "required check "+tc.missing+" ") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
