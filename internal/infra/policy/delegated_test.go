package policy

import (
	"errors"
	"testing"
)

// Principals that a privileged rule or assignment names directly are as
// protected as the members of a protected group.
func TestCheckDelegated_DirectPrincipals(t *testing.T) {
	old := mustParse(t, `{
		"groups": {"bots": ["bot", "infra-b"], "plain": []},
		"combine": [
			{"repo": "*", "principals": ["infra-a", "infra-b", "ops-*"], "capabilities": ["policy:onboard"]},
			{"repo": "a", "principals": ["forge"], "capabilities": ["repo:forge_admin"]},
			{"repo": "*", "principals": ["*"], "capabilities": ["agent-key:manage"]},
			{"repo": "a", "principals": ["infra-b"], "capabilities": ["repo:read"]},
			{"repo": "a", "principals": ["bot"], "capabilities": ["repo:read"]},
		],
		"bundle_assignments": [
			{"bundle": "admins", "principals": ["ann", "root-*"]},
			{"bundle": "reader", "principals": ["rita"]},
		],
	}`).WithBundles(bundlesAged(0))
	rule := func(principal string) func(*Policy) {
		return func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Repo: "*", Principals: []string{principal}, Capabilities: []string{"repo:admin", "repo:write", "pr:merge"}})
		}
	}
	member := func(name string) func(*Policy) {
		return func(p *Policy) { p.Groups["plain"] = []string{name} }
	}
	assign := func(principal string) func(*Policy) {
		return func(p *Policy) {
			p.BundleAssignments = append(p.BundleAssignments, BundleAssignment{Bundle: "reader", Principals: []string{principal}})
		}
	}
	check := func(name string, change func(*Policy), ok bool) {
		t.Helper()
		next := old.Clone().WithBundles(old.bundles)
		change(next)
		if err := CheckDelegated(old, next, Caller{Subject: "infra-a", Username: "infra-a"}); (err == nil) != ok || err != nil && !errors.Is(err, ErrProtected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for who, ok := range map[string]bool{
		"infra-b": false, // policy:onboard
		"forge":   false, // repo:forge_admin on one repository
		"ops-1":   false, // by wildcard
		"ann":     false, // privileged bundle
		"root-1":  false, // privileged bundle by wildcard
		"bot":     true,
		"infra-c": true,
		"ops":     true, // not covered by ops-*
		"rita":    true, // ordinary bundle
	} {
		check("rule for "+who, rule(who), ok)
		check("membership of "+who, member(who), ok)
		check("bundle for "+who, assign(who), ok)
	}
	check("take a peer out of a group", func(p *Policy) { p.Groups["bots"] = []string{"bot"} }, false)
	check("remove a peer's ordinary rule", func(p *Policy) { p.Combine = append(p.Combine[:3], p.Combine[4:]...) }, false)
	check("remove an ordinary rule", func(p *Policy) { p.Combine = p.Combine[:4] }, true)
}
