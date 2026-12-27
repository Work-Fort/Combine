package policy

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain/glob"
)

// This file keeps delegated (policy:onboard) callers from giving or taking away
// rights that release code or change repositories. These rights protect only the
// rules and assignments that give them, and the groups that these name from new
// members, not the principals that hold them.

const (
	capRepoWrite    = "repo:write"
	capRepoAdmin    = "repo:admin"
	capPRMerge      = "pr:merge"
	capWebhookAdmin = "webhook:admin"
)

// workBranchPrefixes start the names of branches that hold work in progress.
var workBranchPrefixes = []string{"feat", "fix", "refactor", "docs", "test", "chore", "perf", "ci", "build", "agent", "wip"}

// right is a capability that a rule or bundle assignment gives.
type right struct {
	capability string
	// group is set if the right goes to new members of this group, instead of
	// being in a rule or assignment that changes.
	group string
	// repos are patterns that a repository must all match. None is no limit.
	repos []string
	// branches are lists of patterns. A branch must match one of every list. No
	// list is no limit.
	branches [][]string
}

// narrow adds the limits of a scope to r.
func (r *right) narrow(scope map[string]string) {
	if repo, ok := scope[scopeRepo]; ok {
		r.repos = append(r.repos, repo)
	}
	if branch, ok := scope[scopeBranch]; ok {
		r.branches = append(r.branches, []string{branch})
	}
}

// rights returns what r gives. It leaves out permissions that cannot be
// resolved, which names counts as "*".
func (r *Rule) rights() []right {
	var out []right
	if len(r.Grants) == 0 {
		for _, c := range r.Capabilities {
			given := right{capability: c, repos: []string{r.Repo}}
			if len(r.Branches) > 0 {
				given.branches = [][]string{r.Branches}
			}
			out = append(out, given)
		}
		return out
	}
	for _, g := range r.Grants {
		caps, _ := g.capabilities()
		for _, c := range caps {
			given := right{capability: c}
			given.narrow(g.Scope)
			out = append(out, given)
		}
	}
	return out
}

// rights returns what an assignment of a known bundle gives.
func (b *Bundles) rights(a BundleAssignment) []right {
	if b == nil || b.bundles[a.Bundle] == nil {
		return nil
	}
	var out []right
	for _, g := range b.bundles[a.Bundle].grants {
		for _, c := range g.caps {
			given := right{capability: c}
			given.narrow(g.grant.GetScope())
			given.narrow(a.Scope)
			out = append(out, given)
		}
	}
	return out
}

// changedRights returns what the rules and bundle assignments give that differ
// between old and proposed, and what new members of groups get.
func changedRights(old, proposed *Policy) ([]right, error) {
	rules, err := ruleDiff(old.Combine, proposed.Combine)
	if err != nil {
		return nil, err
	}
	assignments, err := ruleDiff(old.BundleAssignments, proposed.BundleAssignments)
	if err != nil {
		return nil, err
	}
	var out []right
	for _, r := range rules {
		out = append(out, r.rights()...)
	}
	for _, a := range assignments {
		out = append(out, proposed.bundles.rights(a)...)
	}
	for _, name := range slices.Sorted(maps.Keys(proposed.Groups)) {
		before := old.Groups[name]
		if slices.ContainsFunc(proposed.Groups[name], func(m string) bool { return !slices.Contains(before, m) }) {
			out = append(out, proposed.groupRights(name)...)
		}
	}
	return out, nil
}

// groupRights returns what the rules and bundle assignments of p, central ones
// included, give to a group.
func (p *Policy) groupRights(group string) []right {
	names := func(principals []string) bool {
		return slices.ContainsFunc(principals, func(pr string) bool { return slices.Contains(groupNames(pr), group) })
	}
	var out []right
	for _, r := range p.Combine {
		if names(r.Principals) {
			out = append(out, r.rights()...)
		}
	}
	for _, a := range slices.Concat(p.BundleAssignments, p.centralAssignments()) {
		if names(a.Principals) {
			out = append(out, p.bundles.rights(a)...)
		}
	}
	for i := range out {
		out[i].group = group
	}
	return out
}

// fixedStart returns the text that everything matching pattern starts with, as
// far as it is written before any special syntax.
func fixedStart(pattern string) string {
	nodes, err := glob.Parse(pattern)
	if err != nil || len(nodes) == 0 || nodes[0].Kind != glob.Text {
		return ""
	}
	return nodes[0].Text
}

// ownRepos reports whether r is only for the repositories of the caller's teams, or
// of the projects that the caller leads.
func (r right) ownRepos() bool { return slices.ContainsFunc(r.repos, isCallerScope) }

// namesRepos reports whether a repository pattern starts with a letter or digit.
// scopeSelf and scopeLead name no repository.
func namesRepos(pattern string) bool {
	if isCallerScope(pattern) {
		return false
	}
	start := fixedStart(pattern)
	return start != "" && strings.Contains(idAlnum, start[:1])
}

// isWorkBranches reports whether a branch pattern only matches work branches.
func isWorkBranches(pattern string) bool {
	prefix, _, ok := strings.Cut(fixedStart(pattern), "/")
	return ok && slices.Contains(workBranchPrefixes, prefix)
}

// checkDelegable returns why a delegated admin may not give or take away r, or
// nil. The limits of the repositories themselves are up to CheckDelegatedBranches.
func (r right) checkDelegable() error {
	const repos = `named repositories, such as "flow" or "work/*"`
	named := slices.ContainsFunc(r.repos, namesRepos)
	onWork := slices.ContainsFunc(r.branches, func(patterns []string) bool {
		return !slices.ContainsFunc(patterns, func(p string) bool { return !isWorkBranches(p) })
	})
	what := fmt.Sprintf("rules and bundle assignments that give %s are protected", r.capability)
	if r.group != "" {
		what = fmt.Sprintf("you cannot add members to group %q, because it has %s", r.group, r.capability)
	}
	switch r.capability {
	case capPRMerge, capRepoAdmin, CapRepoCreate:
		return fmt.Errorf("%w: %s; you may grant repo:read, pr:write, and repo:write for %s, and work branches, such as \"feat/*\"", ErrProtected, what, repos)
	case capRepoWrite:
		if !named || !onWork {
			return fmt.Errorf("%w: %s; you may only grant it with a limit to %s, and to work branches, such as \"feat/*\" (every pattern must start with one of %s/)",
				ErrProtected, what, repos, strings.Join(workBranchPrefixes, "/, "))
		}
	case capWebhookAdmin:
		if !named {
			return fmt.Errorf("%w: %s; you may only grant it with a limit to %s", ErrProtected, what, repos)
		}
	}
	return nil
}

// RepoBranches are the branches of a repository that are never work branches.
type RepoBranches struct {
	Repo string
	// Default is the default branch, or empty if it is not known.
	Default string
	// Protected are patterns.
	Protected []string
}

// CheckDelegatedBranches completes CheckDelegated with what depends on the
// repositories: a changed rule or bundle assignment, or one for a group that gets
// new members, must not give repo:write on the default branch or a protected
// branch of one.
//
// list returns the existing repositories whose names satisfy its argument. It is
// only called if the change concerns repo:write. Errors wrap ErrProtected, except
// those of list.
func CheckDelegatedBranches(old, proposed *Policy, list func(matches func(repo string) bool) ([]RepoBranches, error)) error {
	given, err := changedRights(old, proposed)
	if err != nil {
		return err
	}
	var writes []compiledRight
	for _, r := range given {
		if r.capability != capRepoWrite {
			continue
		}
		c, err := r.compile()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrProtected, err)
		}
		writes = append(writes, c)
	}
	if len(writes) == 0 {
		return nil
	}

	repos, err := list(func(repo string) bool {
		return slices.ContainsFunc(writes, func(w compiledRight) bool { return w.matchesRepo(repo) })
	})
	if err != nil {
		return err
	}
	for _, repo := range repos {
		for _, w := range writes {
			if !w.matchesRepo(repo.Repo) {
				continue
			}
			source, member := "a changed rule or bundle assignment", ""
			if w.group != "" {
				member = fmt.Sprintf(", as adding members to group %q does", w.group)
				source = fmt.Sprintf("you cannot add members to group %q, because a rule or bundle assignment for it", w.group)
			}
			if repo.Default == "" {
				return fmt.Errorf("%w: cannot tell the default branch of repository %q, so you cannot change who has repo:write on it%s", ErrProtected, repo.Repo, member)
			}
			if w.matchesBranch(repo.Default) {
				return fmt.Errorf("%w: %s gives repo:write on %q, the default branch of repository %q; you may grant it for other work branches", ErrProtected, source, repo.Default, repo.Repo)
			}
			for _, p := range repo.Protected {
				if w.mayReach(p) {
					return fmt.Errorf("%w: %s may give repo:write on %q, a protected branch of repository %q; you may grant it for other work branches", ErrProtected, source, p, repo.Repo)
				}
			}
		}
	}
	return nil
}

// compiledRight has the limits of a right.
type compiledRight struct {
	group    string
	repos    []*pattern
	branches [][]*pattern
}

func (r right) compile() (compiledRight, error) {
	out := compiledRight{group: r.group}
	all := func(texts []string) ([]*pattern, error) {
		patterns := make([]*pattern, 0, len(texts))
		for _, text := range texts {
			p, err := compilePattern(text)
			if err != nil {
				return nil, fmt.Errorf("invalid pattern %q: %w", text, err)
			}
			patterns = append(patterns, p)
		}
		return patterns, nil
	}
	var err error
	if out.repos, err = all(r.repos); err != nil {
		return out, err
	}
	for _, texts := range r.branches {
		patterns, err := all(texts)
		if err != nil {
			return out, err
		}
		out.branches = append(out.branches, patterns)
	}
	return out, nil
}

// matchesRepo reports whether c may cover repo: any may be someone's own.
func (c compiledRight) matchesRepo(repo string) bool {
	return !slices.ContainsFunc(c.repos, func(p *pattern) bool { return !isCallerScope(p.text) && !p.Match(repo) })
}

// allowsBranch reports whether one pattern of every list satisfies ok.
func (c compiledRight) allowsBranch(ok func(*pattern) bool) bool {
	return !slices.ContainsFunc(c.branches, func(list []*pattern) bool { return !slices.ContainsFunc(list, ok) })
}

func (c compiledRight) matchesBranch(branch string) bool {
	return c.allowsBranch(func(p *pattern) bool { return p.Match(branch) })
}

// mayReach reports whether c may cover a branch that matches protected.
func (c compiledRight) mayReach(protected string) bool {
	other, err := compilePattern(protected)
	if err != nil {
		return true
	}
	return c.allowsBranch(func(p *pattern) bool { return mayOverlap(p, other) })
}

// mayOverlap reports whether some name may match both patterns. For two that are
// not literal it compares only how they start, so it can be true for no name.
func mayOverlap(a, b *pattern) bool {
	switch {
	case a.text == branchNotDefault || b.text == branchNotDefault:
		return true
	case a.literal():
		return b.Match(a.text)
	case b.literal():
		return a.Match(b.text)
	}
	x, y := fixedStart(a.text), fixedStart(b.text)
	return strings.HasPrefix(x, y) || strings.HasPrefix(y, x)
}
