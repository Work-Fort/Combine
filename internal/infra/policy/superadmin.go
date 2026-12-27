package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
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
	ErrSuperAdminRequired = domain.ErrSuperAdminRequired
	// ErrInvalidSuperAdmins is returned when a change would leave the super
	// admin group in a state nobody may save.
	ErrInvalidSuperAdmins = errors.New("invalid super admins")
)

// Bootstrap holds the static daemon configuration that policy evaluation
// depends on. Principals have access whatever the policy says.
type Bootstrap struct {
	// Admins are subjects or usernames that hold every capability with any
	// credential. Deprecated setting.
	Admins []string
	// SuperAdmins are the OIDC subjects of people who are super admins.
	SuperAdmins []string
	// HiveTeams enables team grants and shared permission bundles. It is set when a Hive URL is configured.
	HiveTeams bool
	// RepoDir has the files of the repositories, for rules that depend on the
	// default branch. Without it, those match no branch.
	RepoDir string
	// Leads asks Hive who the Leads of projects are, for rules with "self:lead".
	Leads domain.ProjectLeadDirectory
}

func (b Bootstrap) empty() bool { return len(b.Admins) == 0 && len(b.SuperAdmins) == 0 }

// Caller identifies who is making a request.
type Caller struct {
	Subject string
	// Username is empty if it must not match anything.
	Username string
	// NameVouched is set if Username was assigned to the caller. Otherwise the
	// caller may have picked it, so it matches no wildcards.
	NameVouched bool
	Groups      []string
	Scopes      []string
	// Principal is what team members are matched against, never Username.
	Principal domain.Principal
	// Human is set only when the credential proves that a person is calling.
	Human bool
	// exact is set if only entries that name the caller count, not wildcards.
	exact bool
}

// CallerOf returns the policy view of an authenticated identity.
func CallerOf(id auth.Identity) Caller {
	c := Caller{
		Subject:     id.Subject,
		Username:    id.Username,
		NameVouched: id.NameTrust == auth.NameVouched,
		Groups:      id.Groups,
		Scopes:      id.Scopes,
		Principal:   id.Principal,
		Human:       id.IsHuman(),
	}
	if id.NameTrust == auth.NameForeign {
		c.Username = ""
	}
	return c
}

// is reports whether principal names c exactly; wildcards never do.
func (c Caller) is(principal string) bool {
	if isTeamRef(principal) || hasWildcard(principal) {
		return false
	}
	return (c.Subject != "" && principal == c.Subject) || (c.Username != "" && principal == c.Username)
}

func (c Caller) isAny(principals []string) bool { return slices.ContainsFunc(principals, c.is) }

// subjectIn reports whether principals name c by subject. Usernames don't count
// for super admins, because people may be able to change theirs.
func (c Caller) subjectIn(principals []string) bool {
	return Caller{Subject: c.Subject}.isAny(principals)
}

// ListedSuperAdmin reports whether the subject of c is listed as a super admin,
// regardless of whether the credential qualifies.
func (p *Policy) ListedSuperAdmin(c Caller) bool {
	return p != nil && (c.subjectIn(p.bootstrap.SuperAdmins) || c.subjectIn(p.Groups[SuperAdminGroup]))
}

// NamesSuperAdmin is ListedSuperAdmin, but also true for entries with the
// username of c. Those grant nothing: use it only to protect or explain them.
func (p *Policy) NamesSuperAdmin(c Caller) bool {
	return p != nil && (c.isAny(p.bootstrap.SuperAdmins) || c.isAny(p.Groups[SuperAdminGroup]))
}

// IsSuperAdmin reports whether c is a super admin: named as one, proven to be a
// person, and not using a scoped credential.
func (p *Policy) IsSuperAdmin(c Caller) bool {
	return c.Human && len(c.Scopes) == 0 && p.ListedSuperAdmin(c)
}

// Allows reports whether c may exercise capability on repo (and optional
// branch). It is the check every transport uses.
//
// Without a branch it asks about any branch, so for repo:write that is only the
// first check of a push. AllowsRef decides about each ref.
func (p *Policy) Allows(c Caller, capability, repo, branch string) bool {
	return p.allows(c, capability, target{repo: repo, branch: branch})
}

// AllowsOutsideBranches reports whether c may write to what is not on a branch of
// repo, such as tags. Rules, grants and bundles that limit repo:write to
// branches do not allow it, unless one of their patterns is "*".
func (p *Policy) AllowsOutsideBranches(c Caller, repo string) bool {
	return p.allows(c, "repo:write", target{repo: repo, mode: modeOutsideBranches})
}

// AllowsRef reports whether c may write to ref of repo, a full name such as
// "refs/heads/main". Everything but a branch, also an empty ref, needs
// AllowsOutsideBranches.
func (p *Policy) AllowsRef(c Caller, repo, ref string) bool {
	return p.allows(c, capRepoWrite, refTarget(repo, ref))
}

// refTarget returns the target of a write to ref.
func refTarget(repo, ref string) target {
	if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok && branch != "" {
		return target{repo: repo, branch: branch}
	}
	return target{repo: repo, mode: modeOutsideBranches}
}

func (p *Policy) allows(c Caller, capability string, t target) bool {
	return p.decide(c, capability, t) == yes
}

func (p *Policy) decide(c Caller, capability string, t target) answer {
	if _, known := KnownCapabilities[capability]; !known || !ScopeAllows(c.Scopes, capability) {
		return no
	}
	if !explicitOnly(capability) && p.IsSuperAdmin(c) {
		return yes
	}
	return p.can(c, capability, t)
}

// AllowsOwner reports whether the policy lets owner, whom a trusted service
// names without a credential, exercise capability on repo. Only rules for the
// owner's ID, for policy groups that list it and for Hive teams count. Usernames,
// wildcards, OIDC groups, and super and bootstrap admin status do not, because
// nothing here proves them.
func (p *Policy) AllowsOwner(owner domain.Principal, capability, repo string) bool {
	if !owner.Valid() || strings.TrimSpace(owner.ID) != owner.ID {
		return false
	}
	c := Caller{Subject: owner.ID, Principal: owner, exact: true}
	return p.WithoutBootstrapAdmins().Can(c, capability, repo, "")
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
		assignments, err := ruleDiff(old.BundleAssignments, proposed.BundleAssignments)
		if err != nil {
			return err
		}
		var principals []string
		for _, r := range rules {
			principals = append(principals, r.Principals...)
		}
		for _, a := range assignments {
			principals = append(principals, a.Principals...)
		}
		for _, pr := range principals {
			if strings.TrimSpace(pr) == "group:"+SuperAdminGroup {
				return fmt.Errorf("%w: rules for group %q are protected", ErrSuperAdminRequired, SuperAdminGroup)
			}
		}
	}

	for _, m := range change.Added {
		if isTeamRef(m) {
			return fmt.Errorf("%w: %q: %w", ErrInvalidSuperAdmins, m, errTeamSuperAdmin)
		}
		if hasWildcard(m) || strings.HasPrefix(m, groupPrefix) {
			return fmt.Errorf("%w: %q must be an OIDC subject, not a wildcard or group", ErrInvalidSuperAdmins, m)
		}
		kind, _, err := lookUpSuperAdmin(ctx, store, m)
		if err != nil {
			return err
		}
		if kind == entryMachine {
			return fmt.Errorf("%w: %q is an agent or service; only people can be super admins", ErrInvalidSuperAdmins, m)
		}
	}

	if len(change.Removed) > 0 {
		left, err := AnySuperAdmin(ctx, store, slices.Concat(old.bootstrap.SuperAdmins, proposed.Groups[SuperAdminGroup]))
		if err != nil {
			return err
		}
		if !left {
			return fmt.Errorf("%w: refusing to remove the last super admin; add another by OIDC subject or configure --bootstrap-super-admin", ErrInvalidSuperAdmins)
		}
	}
	return nil
}

// AnySuperAdmin reports whether any of entries can make someone a super admin.
// Wildcards, usernames, and the IDs of agents and services cannot.
func AnySuperAdmin(ctx context.Context, store domain.IdentityStore, entries []string) (bool, error) {
	for _, m := range entries {
		if hasWildcard(m) || isTeamRef(m) || strings.HasPrefix(m, groupPrefix) {
			continue
		}
		kind, _, err := lookUpSuperAdmin(ctx, store, m)
		if err != nil {
			return false, err
		}
		if kind == entryPerson || kind == entryUnknown {
			return true, nil
		}
	}
	return false, nil
}

// SuperAdminWarnings describes the super admin entries of p that are usernames,
// which grant nothing. unknown lists the entries that match no stored identity:
// subjects of people who have not signed in yet, or mistakes.
func (p *Policy) SuperAdminWarnings(ctx context.Context, store domain.IdentityStore) (warnings, unknown []string, err error) {
	if p == nil {
		return nil, nil, nil
	}
	for _, src := range []struct {
		setting string
		entries []string
	}{
		{"--bootstrap-super-admin", p.bootstrap.SuperAdmins},
		{fmt.Sprintf("the policy group %q", SuperAdminGroup), p.Groups[SuperAdminGroup]},
	} {
		for _, m := range missingFrom(nil, src.entries) {
			if hasWildcard(m) {
				continue // reported by WildcardWarnings
			}
			kind, ident, err := lookUpSuperAdmin(ctx, store, m)
			switch {
			case err != nil:
				return nil, nil, err
			case kind == entryUsername:
				warnings = append(warnings, fmt.Sprintf("%s lists the username %q, which grants nothing: super admins are matched by OIDC subject only. Replace it with %q if that is the right person",
					src.setting, m, ident.ID))
			case kind == entryUnknown:
				unknown = append(unknown, m)
			}
		}
	}
	return warnings, unknown, nil
}

type superAdminEntry int

const (
	entryUnknown  superAdminEntry = iota // perhaps someone who has not signed in yet
	entryPerson                          // the ID of a person
	entryUsername                        // only the username of a person
	entryMachine                         // an agent or service
)

// lookUpSuperAdmin says what a super admin entry refers to. Every request
// checks the credential again.
func lookUpSuperAdmin(ctx context.Context, store domain.IdentityStore, entry string) (superAdminEntry, *domain.Identity, error) {
	for _, l := range []struct {
		find   func(context.Context, string) (*domain.Identity, error)
		person superAdminEntry
	}{{store.GetIdentityByID, entryPerson}, {store.GetIdentityByUsername, entryUsername}} {
		ident, err := l.find(ctx, entry)
		switch {
		case errors.Is(err, domain.ErrIdentityNotFound):
		case err != nil:
			return entryUnknown, nil, fmt.Errorf("look up %q: %w", entry, err)
		case MayBePerson(ident):
			return l.person, ident, nil
		default:
			return entryMachine, ident, nil
		}
	}
	return entryUnknown, nil, nil
}

// MayBePerson reports whether a stored identity can be a person's. ID tokens
// used to be stored as services until the next sign-in, so a service only counts
// as one if its ID is its name, as for those that Combine creates.
func MayBePerson(ident *domain.Identity) bool {
	switch ident.Type {
	case domain.IdentityTypeUser:
		return true
	case domain.IdentityTypeService:
		return ident.ID != ident.Username || uuid.Validate(ident.ID) == nil
	}
	return false
}
