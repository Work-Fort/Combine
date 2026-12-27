package domain

import (
	"errors"
	"slices"
	"testing"
)

func TestCheckReviewed(t *testing.T) {
	ok := func(by, head string) ReviewVerdict { return ReviewVerdict{By: by, Approved: true, HeadSHA: head} }
	no := func(by, head string) ReviewVerdict { return ReviewVerdict{By: by, HeadSHA: head} }
	for name, c := range map[string]struct {
		verdicts []ReviewVerdict
		head     string
		want     bool
	}{
		"approved":                    {[]ReviewVerdict{ok("b", "h")}, "h", true},
		"none":                        {nil, "h", false},
		"another commit":              {[]ReviewVerdict{ok("b", "g")}, "h", false},
		"a review without a commit":   {[]ReviewVerdict{ok("b", "")}, "h", false},
		"no head":                     {[]ReviewVerdict{ok("b", "")}, "", false},
		"by the author":               {[]ReviewVerdict{ok("Author", "h")}, "h", false},
		"by nobody known":             {[]ReviewVerdict{ok("", "h")}, "h", false},
		"changed their mind":          {[]ReviewVerdict{ok("b", "h"), no("B", "h")}, "h", false},
		"approved after all":          {[]ReviewVerdict{no("b", "h"), ok("b", "h")}, "h", true},
		"somebody else wants changes": {[]ReviewVerdict{ok("b", "h"), no("c", "h")}, "h", false},
		"changes to an older commit":  {[]ReviewVerdict{no("c", "g"), ok("b", "h")}, "h", true},
	} {
		err := CheckReviewed(c.verdicts, "author", c.head)
		if (err == nil) != c.want || err != nil && !(errors.Is(err, ErrReviewNeeded) && errors.Is(err, ErrMergeCeiling)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckChecks(t *testing.T) {
	check := func(name, state string) ForgeCheck { return ForgeCheck{Name: name, State: state} }
	for name, c := range map[string]struct {
		checks   []ForgeCheck
		required []string
		known    bool
		want     bool
	}{
		"required passed":               {[]ForgeCheck{check("a", ForgeCheckSuccess), check("b", ForgeCheckFailure)}, []string{"a"}, true, true},
		"required missing":              {[]ForgeCheck{check("b", ForgeCheckSuccess)}, []string{"a"}, true, false},
		"required pending":              {[]ForgeCheck{check("a", ForgeCheckPending)}, []string{"a"}, true, false},
		"one of the same name failed":   {[]ForgeCheck{check("a", ForgeCheckSuccess), check("a", ForgeCheckFailure)}, []string{"a"}, true, false},
		"skipped":                       {[]ForgeCheck{check("a", "skipped")}, []string{"a"}, true, true},
		"none required, none there":     {nil, nil, true, true},
		"none required, one failed":     {[]ForgeCheck{check("a", ForgeCheckFailure)}, nil, true, false},
		"none required, all passed":     {[]ForgeCheck{check("a", ForgeCheckSuccess), check("b", "neutral")}, nil, true, true},
		"rules unknown, none there":     {nil, nil, false, false},
		"rules unknown, all passed":     {[]ForgeCheck{check("a", ForgeCheckSuccess)}, nil, false, false},
		"rules known in part, all good": {[]ForgeCheck{check("a", ForgeCheckSuccess)}, []string{"a"}, false, false},
	} {
		err := CheckChecks(c.checks, c.required, c.known)
		if (err == nil) != c.want || err != nil && !(errors.Is(err, ErrChecksNeeded) && errors.Is(err, ErrMergeCeiling)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRequiredChecks(t *testing.T) {
	a, b, c := []string{"test", "lint"}, []string{"test"}, []string{"other"}
	rules := []ForgeBranchRule{
		{Targets: []string{ForgeTargetDefaultBranch}, RequiredStatusChecks: &a},
		{Targets: []string{"main"}, RequiredStatusChecks: &b},
		{Targets: []string{"release/*"}, RequiredStatusChecks: &c},
		{Targets: []string{"main"}},
	}
	if got := RequiredChecks(rules, "main", "main"); !slices.Equal(got, []string{"lint", "test"}) {
		t.Errorf("main = %v", got)
	}
	if got := RequiredChecks(rules, "feature", "main"); len(got) != 0 {
		t.Errorf("feature = %v", got)
	}
}
