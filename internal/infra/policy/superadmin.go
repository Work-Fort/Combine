package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tailscale/hujson"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
)

// SuperAdminGroup is the policy group whose human members are super admins.
// Only membership in the policy document counts, never a token's groups claim.
const SuperAdminGroup = "super_admin"

var (
	// ErrSuperAdminRequired is returned when anyone but a super admin attempts
	// a change reserved for super admins.
	ErrSuperAdminRequired = errors.New("change requires super admin")
	// ErrInvalidSuperAdmins is returned when a change would leave the super
	// admin group in a state nobody may save.
	ErrInvalidSuperAdmins = errors.New("invalid super admins")
)

// Bootstrap holds the static daemon configuration that policy evaluation
// depends on. Principals are subjects or usernames and have access whatever the
// policy says.
type Bootstrap struct {
	// Admins hold every capability with any credential. Deprecated setting.
	Admins []string
	// SuperAdmins are super admins, provided they are people.
	SuperAdmins []string
	// HiveTeams enables team grants. It is set when a Hive URL is configured.
	HiveTeams bool
}

func (b Bootstrap) empty() bool { return len(b.Admins) == 0 && len(b.SuperAdmins) == 0 }

// Caller identifies who is making a request.
type Caller struct {
	Subject  string
	Username string
	Groups   []string
	Scopes   []string
	// Principal is what team members are matched against, never Username.
	Principal domain.Principal
	// Human is set only when the credential proves that a person is calling.
	Human bool
}

// CallerOf returns the policy view of an authenticated identity.
func CallerOf(id auth.Identity) Caller {
	return Caller{
		Subject:   id.Subject,
		Username:  id.Username,
		Groups:    id.Groups,
		Scopes:    id.Scopes,
		Principal: id.Principal,
		Human:     id.IsHuman(),
	}
}

// is reports whether principal names c exactly; wildcards never do.
func (c Caller) is(principal string) bool {
	if isTeamRef(principal) || hasWildcard(principal) {
		return false
	}
	return (c.Subject != "" && principal == c.Subject) || (c.Username != "" && principal == c.Username)
}

func (c Caller) isAny(principals []string) bool { return slices.ContainsFunc(principals, c.is) }

// ListedSuperAdmin reports whether c is named as a super admin, regardless of
// whether the credential qualifies.
func (p *Policy) ListedSuperAdmin(c Caller) bool {
	return p != nil && (c.isAny(p.bootstrap.SuperAdmins) || c.isAny(p.Groups[SuperAdminGroup]))
}

// IsSuperAdmin reports whether c is a super admin: named as one, proven to be a
// person, and not using a scoped credential.
func (p *Policy) IsSuperAdmin(c Caller) bool {
	return c.Human && len(c.Scopes) == 0 && p.ListedSuperAdmin(c)
}

// Allows reports whether c may exercise capability on repo (and optional
// branch). It is the check every transport uses.
func (p *Policy) Allows(c Caller, capability, repo, branch string) bool {
	if _, known := KnownCapabilities[capability]; !known || !ScopeAllows(c.Scopes, capability) {
		return false
	}
	return p.IsSuperAdmin(c) || p.Can(c, capability, repo, branch)
}

// salvageSuperAdmins extracts the super admin group from a stored policy that
// no longer validates, so that a broken policy neither locks super admins out
// nor lets others replace them.
func salvageSuperAdmins(data []byte) map[string][]string {
	std, err := hujson.Standardize(data)
	if err != nil {
		return nil
	}
	var doc struct {
		Groups map[string]json.RawMessage `json:"groups"`
	}
	if err := json.Unmarshal(std, &doc); err != nil {
		return nil
	}
	var members []string
	if err := json.Unmarshal(doc.Groups[SuperAdminGroup], &members); err != nil {
		return nil
	}
	return map[string][]string{SuperAdminGroup: members}
}

// SuperAdminChange is the difference in super admin group membership between
// two policies.
type SuperAdminChange struct {
	Added, Removed []string
}

// Empty reports whether membership is unchanged.
func (c SuperAdminChange) Empty() bool { return len(c.Added) == 0 && len(c.Removed) == 0 }

func (c SuperAdminChange) String() string {
	return fmt.Sprintf("added %q, removed %q", c.Added, c.Removed)
}

// DiffSuperAdmins compares super admin group membership.
func DiffSuperAdmins(old, proposed *Policy) SuperAdminChange {
	before, after := old.Groups[SuperAdminGroup], proposed.Groups[SuperAdminGroup]
	return SuperAdminChange{Added: missingFrom(before, after), Removed: missingFrom(after, before)}
}

// missingFrom returns the entries of list that are not in base.
func missingFrom(base, list []string) []string {
	var out []string
	for _, v := range list {
		if !slices.Contains(base, v) && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// CheckSuperAdmins verifies that replacing old with proposed respects the
// protection of super admins. old must carry the bootstrap principals. Errors
// wrap ErrSuperAdminRequired or ErrInvalidSuperAdmins, except store failures.
func CheckSuperAdmins(ctx context.Context, store domain.IdentityStore, old, proposed *Policy, caller Caller) error {
	change := DiffSuperAdmins(old, proposed)
	_, had := old.Groups[SuperAdminGroup]
	_, has := proposed.Groups[SuperAdminGroup]

	if !old.IsSuperAdmin(caller) {
		if had != has || !change.Empty() {
			return fmt.Errorf("%w: group %q is protected", ErrSuperAdminRequired, SuperAdminGroup)
		}
		rules, err := ruleDiff(old.Combine, proposed.Combine)
		if err != nil {
			return err
		}
		for _, r := range rules {
			for _, pr := range r.Principals {
				if strings.TrimSpace(pr) == "group:"+SuperAdminGroup {
					return fmt.Errorf("%w: rules for group %q are protected", ErrSuperAdminRequired, SuperAdminGroup)
				}
			}
		}
	}

	for _, m := range change.Added {
		if isTeamRef(m) {
			return fmt.Errorf("%w: %q: %w", ErrInvalidSuperAdmins, m, errTeamSuperAdmin)
		}
		if hasWildcard(m) || strings.HasPrefix(m, groupPrefix) {
			return fmt.Errorf("%w: %q must be a subject or username, not a wildcard or group", ErrInvalidSuperAdmins, m)
		}
		machine, err := isKnownMachine(ctx, store, m)
		if err != nil {
			return err
		}
		if machine {
			return fmt.Errorf("%w: %q is an agent or service; only people can be super admins", ErrInvalidSuperAdmins, m)
		}
	}

	if len(change.Removed) > 0 {
		// Entries for agents and services have no effect, nor do wildcards, so
		// they don't count.
		for _, m := range slices.Concat(old.bootstrap.SuperAdmins, proposed.Groups[SuperAdminGroup]) {
			if hasWildcard(m) {
				continue
			}
			machine, err := isKnownMachine(ctx, store, m)
			if err != nil {
				return err
			}
			if !machine {
				return nil
			}
		}
		return fmt.Errorf("%w: refusing to remove the last super admin; add another or configure --bootstrap-super-admin", ErrInvalidSuperAdmins)
	}
	return nil
}

// isKnownMachine reports whether principal names a stored agent or service.
// Unknown principals may be people who have not signed in yet; every request
// checks the credential again.
func isKnownMachine(ctx context.Context, store domain.IdentityStore, principal string) (bool, error) {
	for _, lookup := range []func(context.Context, string) (*domain.Identity, error){
		store.GetIdentityByID, store.GetIdentityByUsername,
	} {
		ident, err := lookup(ctx, principal)
		switch {
		case errors.Is(err, domain.ErrIdentityNotFound):
		case err != nil:
			return false, fmt.Errorf("look up %q: %w", principal, err)
		case ident.Type != domain.IdentityTypeUser:
			return true, nil
		}
	}
	return false, nil
}
