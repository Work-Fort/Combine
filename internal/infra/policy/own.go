package policy

import (
	"context"
	"path/filepath"
	"slices"
	"sync"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// This file decides about grants that depend on the repository: those for the
// caller's own repositories (scopeSelf; leads.go has those for Leads), and those for every branch but the
// default one (branchNotDefault).
//
// A repository is a caller's own if it has a Hive project and the caller is in
// the one team that owns this project now. Nothing is a caller's own if the
// project is unknown or listed by several teams, or if the copy of the teams is
// too old.

// CapRepoCreate creates a repository for a Hive project of the caller's own team.
// It allows nothing on repositories that exist, and nobody holds it for the
// projects of other teams. See MayCreateFor.
const CapRepoCreate = "repo:create"

// branchNotDefault is the branch pattern for every branch but the default one of
// the repository. Git allows no "~" in the name of a branch. It matches nothing
// while the default branch is unknown or doesn't exist: the first push to an
// empty repository decides which branch is the default.
const branchNotDefault = "!~DEFAULT_BRANCH"

// RepoReader reads the repositories that rules depend on.
type RepoReader interface {
	GetRepoByName(ctx context.Context, name string) (*domain.Repo, error)
	ListRepos(ctx context.Context) ([]*domain.Repo, error)
}

// Repos looks up facts about repositories, each at most once, so it must not
// outlive a request. What it cannot find out counts as unknown. A nil *Repos
// knows nothing.
type Repos struct {
	ctx   context.Context
	store RepoReader
	dir   string

	mu       sync.Mutex
	projects map[string]string
	failed   map[string]error
	defaults map[string]string
	linked   []string
	listed   bool
}

// NewRepos returns a Repos for the repositories of store, whose files are in dir.
func NewRepos(ctx context.Context, store RepoReader, dir string) *Repos {
	return &Repos{ctx: ctx, store: store, dir: dir, projects: map[string]string{}, failed: map[string]error{}, defaults: map[string]string{}}
}

// project returns the ID of the Hive project of a repository, or "".
func (r *Repos) project(name string) string {
	id, _ := r.lookUpProject(name)
	return id
}

// lookUpProject is project, but it returns an error if the project can't be read.
func (r *Repos) lookUpProject(name string) (string, error) {
	if r == nil || name == "" {
		return "", nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id, known := r.projects[name]
	if !known {
		repo, err := r.store.GetRepoByName(r.ctx, name)
		switch {
		case err == nil:
			id = repo.ProjectID
		case !errNoRepo(err):
			log.Error("cannot read the project of a repository, so its team gets no access", "repo", name, "err", err)
			r.failed[name] = err
		}
		r.projects[name] = id
	}
	return id, r.failed[name]
}

// linkedProjects returns the IDs of all projects that have a repository.
func (r *Repos) linkedProjects() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.listed {
		r.listed = true
		repos, err := r.store.ListRepos(r.ctx)
		if err != nil {
			log.Error("cannot list the projects of repositories", "err", err)
		}
		for _, repo := range repos {
			if repo.ProjectID != "" && !slices.Contains(r.linked, repo.ProjectID) {
				r.linked = append(r.linked, repo.ProjectID)
			}
		}
	}
	return r.linked
}

// defaultBranch returns the default branch of a repository if it exists, or "".
func (r *Repos) defaultBranch(name string) string {
	if r == nil || r.dir == "" || name == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	branch, known := r.defaults[name]
	if !known {
		repo, err := git.Open(filepath.Join(r.dir, filepath.FromSlash(name)+".git"))
		if err == nil {
			if b := repo.DefaultBranch(); b != "" {
				if _, err := repo.ShowRefVerify("refs/heads/" + b); err == nil {
					branch = b
				}
			}
		}
		r.defaults[name] = branch
	}
	return branch
}

// WithRepos returns a copy of p that evaluates rules that depend on the
// repository against r.
func (p *Policy) WithRepos(r *Repos) *Policy {
	if p == nil {
		return nil
	}
	cp := *p
	cp.repos = r
	return &cp
}

// owns reports whether t is c's own. For CapRepoCreate this is about the project
// of t, or about any project if it names none.
func (p *Policy) owns(c Caller, capability string, t target) bool {
	if capability == CapRepoCreate {
		if t.project == "" && t.team != "" {
			return p.teams.HasMember(t.team, c.Principal)
		}
		if t.project == "" {
			return len(p.teams.ProjectsOf(c.Principal)) > 0
		}
		return p.teams.OwnsProject(c.Principal, t.project)
	}
	if t.mode == modeAnywhere {
		return slices.ContainsFunc(p.repos.linkedProjects(), func(id string) bool { return p.teams.OwnsProject(c.Principal, id) })
	}
	id := p.repos.project(t.repo)
	return id != "" && p.teams.OwnsProject(c.Principal, id)
}

// forCaller returns t with what matching needs to know about c.
func (p *Policy) forCaller(c Caller, capability string, t target) target {
	t = p.withDefaultBranch(t)
	t.own = sync.OnceValue(func() bool { return p.owns(c, capability, t) })
	return t
}

func (p *Policy) withDefaultBranch(t target) target {
	t.defaultBranch = func() string { return p.repos.defaultBranch(t.repo) }
	return t
}

// covers reports whether h applies to c, one of its principals. Only a grant for
// Leads can be unknown.
func (p *Policy) covers(h hit, c Caller) answer {
	switch {
	case h.own && !p.owns(c, h.capability, h.target):
		return no
	case h.lead:
		return p.isLead(c, h.capability, h.target)
	}
	return yes
}

// ownOnly reports whether a grant with these scopes gives capability only on the
// caller's own repositories or projects.
func ownOnly(capability string, scopes ...map[string]string) bool {
	return capability == CapRepoCreate ||
		slices.ContainsFunc(scopes, func(s map[string]string) bool { return s[scopeRepo] == scopeSelf })
}

// callerBound reports whether it depends on the caller what a grant with these
// scopes is for.
func callerBound(capability string, scopes ...map[string]string) bool {
	return ownOnly(capability, scopes...) || leadOnly(scopes...)
}

// isOwn reports whether t is the caller's own.
func (t target) isOwn() bool { return t.assumeOwn || t.own != nil && t.own() }

// onBranch reports whether p, a branch pattern, matches the branch of t.
func (p *pattern) onBranch(t target) bool {
	if p.text != branchNotDefault {
		return p.Match(t.branch)
	}
	if t.branch == "" || t.defaultBranch == nil {
		return false
	}
	def := t.defaultBranch()
	return def != "" && t.branch != def
}

// onRepo reports whether p, a repository pattern, matches the repository of t.
func (p *pattern) onRepo(t target) bool {
	switch p.text {
	case scopeSelf:
		return t.isOwn()
	case scopeLead:
		return t.assumeOwn || t.assumeLead
	}
	return p.Match(t.repo)
}

// MayCreateFor reports whether c may create the repository repo for a Hive
// project: a team owns the project now, and c is in it and has CapRepoCreate. A
// super admin or bootstrap admin need not be in the team. The caller must refuse
// a name that is taken.
func (p *Policy) MayCreateFor(c Caller, repo, projectID string) bool {
	return p != nil && repo != "" && p.teams.HasProject(projectID) &&
		p.allows(c, CapRepoCreate, target{repo: repo, project: projectID})
}

// MaySetProject reports whether c may link the repository repo to a Hive project,
// or to none if projectID is empty. This changes who has access, so it needs
// repo:admin on the repository and MayCreateFor for the new project.
func (p *Policy) MaySetProject(c Caller, repo, projectID string) bool {
	return p != nil && repo != "" && p.Allows(c, capRepoAdmin, repo, "") &&
		(projectID == "" || p.MayCreateFor(c, repo, projectID))
}

// dependsOnOwner reports whether rules or bundle assignments of p give something
// only to the team that owns a repository or project, or to its Leads.
func (p *Policy) dependsOnOwner() bool {
	for r := range p.plainRules() {
		if isCallerScope(r.Repo) || slices.Contains(r.Capabilities, CapRepoCreate) {
			return true
		}
	}
	return slices.ContainsFunc(p.BundleAssignments, func(a BundleAssignment) bool {
		return callerBound("", a.Scope) || slices.ContainsFunc(p.bundles.rights(a), func(r right) bool { return r.ownRepos() })
	})
}
