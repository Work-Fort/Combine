package policy

import (
	"strings"
	"testing"
)

type panicking struct{}

func (panicking) Match(string) bool { panic("index out of range") }

// TestPanickingPattern checks that a panic in a pattern denies, and only what
// needs that pattern.
func TestPanickingPattern(t *testing.T) {
	p, err := Parse([]byte(`{"combine": [
		{"repo": "a*", "principals": ["x"], "capabilities": ["combine:repo:read"]},
		{"repo": "flow", "branches": ["b*"], "principals": ["x"], "capabilities": ["combine:repo:write"]},
		{"repo": "ab", "principals": ["x"], "capabilities": ["combine:repo:read"]},
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	can := func(capability, repo, branch string) bool {
		return p.Can(Caller{Username: "x"}, capability, repo, branch)
	}
	if !can("repo:read", "abc", "") || !can("repo:write", "flow", "b1") {
		t.Fatal("the policy does not work")
	}
	p.Combine[0].repoGlob.matcher = panicking{}
	p.Combine[1].branchGlobs[0].matcher = panicking{}
	if can("repo:read", "abc", "") || can("repo:write", "flow", "b1") {
		t.Error("a pattern that panics grants access")
	}
	if !can("repo:read", "ab", "") {
		t.Error("a pattern that panics disables other rules")
	}

	scope, err := compileScope(map[string]string{scopeRepo: "a*"})
	if err != nil {
		t.Fatal(err)
	}
	if !scope.matches([]string{scopeRepo}, target{repo: "ab"}) {
		t.Fatal("the scope does not work")
	}
	scope[scopeRepo].matcher = panicking{}
	if scope.matches([]string{scopeRepo}, target{repo: "ab"}) {
		t.Error("a scope that panics matches")
	}
}

// TestPatternsThatFailedBefore checks patterns on which the former glob library
// panicked, or granted more or less than they say, in every place of a policy.
func TestPatternsThatFailedBefore(t *testing.T) {
	for _, c := range []struct{ pattern, yes, no string }{
		{"*a{,}", "aa", "ab"},
		{"x{*,y}z", "xaz", "xy"},
		{"ab*ab", "abab", "ab"},
		{"{?,ab}c", "xc", "c"},
	} {
		p, err := Parse([]byte(strings.ReplaceAll(`{"combine": [
			{"repo": "PATTERN", "principals": ["repo"], "capabilities": ["combine:repo:read"]},
			{"repo": "*", "branches": ["PATTERN"], "principals": ["branch"], "capabilities": ["combine:repo:write"]},
			{"principals": ["grant"], "grants": [{"permission": "combine:repo:read", "scope": {"repo": "PATTERN"}}]},
		]}`, "PATTERN", c.pattern)))
		if err != nil {
			t.Errorf("%q: %v", c.pattern, err)
			continue
		}
		for name, want := range map[string]bool{c.yes: true, c.no: false} {
			for user, got := range map[string]bool{
				"repo":   p.Can(Caller{Username: "repo"}, "repo:read", name, ""),
				"branch": p.Can(Caller{Username: "branch"}, "repo:write", "flow", name),
				"grant":  p.Can(Caller{Username: "grant"}, "repo:read", name, ""),
			} {
				if got != want {
					t.Errorf("%q as %s pattern: %q = %t", c.pattern, user, name, got)
				}
			}
		}
	}

	_, err := Parse([]byte(`{"combine": [{"repo": "x[a-z0-9]", "principals": ["x"], "capabilities": ["repo:read"]}]}`))
	if err == nil || !strings.Contains(err.Error(), `"x[a-z0-9]"`) {
		t.Errorf("an invalid pattern is not named: %v", err)
	}
}
