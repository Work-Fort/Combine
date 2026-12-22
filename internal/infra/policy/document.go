package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Canonical returns the validated JSON form of p as stored in the database.
// Rule order is preserved.
func (p *Policy) Canonical() ([]byte, error) {
	doc := Policy{Groups: p.Groups, Combine: p.Combine, BundleAssignments: p.BundleAssignments}
	if doc.Groups == nil {
		doc.Groups = map[string][]string{}
	}
	if doc.Combine == nil {
		doc.Combine = []Rule{}
	}
	data, err := json.Marshal(&doc)
	if err != nil {
		return nil, fmt.Errorf("encode policy: %w", err)
	}
	return data, nil
}

// Clone returns a deep copy of the policy document (without bootstrap
// principals), safe to mutate before re-validating with Canonical and Parse.
func (p *Policy) Clone() *Policy {
	out := &Policy{Groups: map[string][]string{}}
	if p == nil {
		return out
	}
	for name, members := range p.Groups {
		out.Groups[name] = slices.Clone(members)
	}
	for _, r := range p.Combine {
		out.Combine = append(out.Combine, Rule{
			Repo:         r.Repo,
			Principals:   slices.Clone(r.Principals),
			Capabilities: slices.Clone(r.Capabilities),
			Branches:     slices.Clone(r.Branches),
		})
	}
	for _, a := range p.BundleAssignments {
		a.Principals, a.Scope = slices.Clone(a.Principals), maps.Clone(a.Scope)
		out.BundleAssignments = append(out.BundleAssignments, a)
	}
	return out
}

// HasAdminGrant reports whether the document gives anyone policy:admin, through
// a rule or as a super admin. Bundles don't count: their privileged grants stop
// while Hive is unreachable.
func (p *Policy) HasAdminGrant(ctx context.Context, store domain.IdentityStore) (bool, error) {
	if found, err := AnySuperAdmin(ctx, store, p.Groups[SuperAdminGroup]); found || err != nil {
		return found, err
	}
	for _, r := range p.Combine {
		if r.Repo != "*" || len(r.Branches) > 0 || !matchCapability(r.Capabilities, CapPolicyAdmin) {
			continue
		}
		for _, pr := range r.Principals {
			// A group may be populated by token claims, so it counts even
			// when the document lists no members.
			if pr != "" && principalWildcardProblem(pr) == "" {
				return true, nil
			}
		}
	}
	return false, nil
}
