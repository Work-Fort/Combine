package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
)

// CallerIsPerson reports whether the credential in ctx proves that a person is
// calling, see CeilingCaller.
func (d *Backend) CallerIsPerson(ctx context.Context) bool {
	return d.CeilingCaller(ctx).Person
}

// CeilingCaller returns what the credential in ctx proves to a merge ceiling: that
// a person is calling, or which agent of Hive. A person is an OIDC sign-in of
// somebody that Hive doesn't list as an agent. What the request says about its
// caller never counts.
func (d *Backend) CeilingCaller(ctx context.Context) domain.CeilingCaller {
	id, ok := domain.CallerFromContext(ctx)
	switch {
	case !ok:
		return domain.CeilingCaller{}
	case id.IsHuman() && id.Subject != "" && !d.mayBeAgent(ctx, id.Subject):
		return domain.CeilingCaller{Person: true}
	case id.Principal.Kind == domain.PrincipalAgent:
		return domain.CeilingCaller{AgentID: id.Principal.ID}
	}
	return domain.CeilingCaller{}
}

// mayBeAgent reports whether Hive lists id as an agent. A process that can't know,
// such as a command, never takes anyone for a person.
func (d *Backend) mayBeAgent(ctx context.Context, id string) bool {
	return d.cfg.Ports.Policies == nil || d.cfg.Ports.Policies.Current(ctx).HasAgent(id)
}

// branchWrite is a change to a branch, for checkMergeCeiling.
type branchWrite struct {
	change domain.BranchChange
	branch string
	// upstreamDefault returns the default branch of the upstream, or "" if it is
	// unknown: then any branch could be it. Nil for changes in Combine only.
	upstreamDefault func() string
}

// checkMergeCeiling returns a domain.MergeCeilingError if the merge ceiling of
// the repository doesn't allow w. Everything that changes a branch calls it,
// except the sync from the upstream, which isn't a merge.
// TestBranchWritersCheckMergeCeiling fails for code that doesn't.
//
// It reads the ceiling from the database, because the cache of this process may
// not have the latest one. If it can't, the change is refused. If it needs to know
// who is a Lead, it asks Hive each time, and returns
// domain.ErrProjectLeadsUnavailable if it can't. So call it right before the
// change, also for work that waited in a queue.
func (d *Backend) checkMergeCeiling(ctx context.Context, name string, w branchWrite, caller domain.CeilingCaller) error {
	repo, err := d.store.GetRepoByName(ctx, sanitize.Repo(name))
	if errors.Is(err, domain.ErrNotFound) {
		return domain.ErrRepoNotFound
	}
	if err != nil {
		return fmt.Errorf("read merge policy: %w", err)
	}
	return repo.MergeCeiling.Check(w.change, caller.Person, func() bool {
		if d.isMainBranch(repo, w.branch) {
			return true
		}
		if w.upstreamDefault == nil {
			return false
		}
		def := w.upstreamDefault()
		return def == "" || def == w.branch
	}, func() error {
		return domain.CheckProjectLead(ctx, d.cfg.ProjectLeads, caller.Principal(), repo.ProjectID)
	})
}

// isMainBranch reports whether branch is a main branch of repo: its default
// branch and, with an upstream, the branches that sync with it, main and master.
// As long as the default branch has no commit every branch is one, because the
// first one that is pushed becomes the default branch.
func (d *Backend) isMainBranch(repo *domain.Repo, branch string) bool {
	r, err := d.OpenRepo(repo.Name)
	if err != nil {
		return true
	}
	def := r.DefaultBranch()
	if def == "" || def == branch {
		return true
	}
	if _, err := r.RefID("refs/heads/" + def); err != nil {
		return true
	}
	return repo.UpstreamURL != "" &&
		(branch == "main" || branch == "master" || matchesAnyGlob(repo.UpstreamPublicBranches, branch))
}

// CheckMerge reports whether the caller in ctx may merge into a branch of a
// repository in Combine, as far as its merge ceiling goes. MergePullRequest
// checks it again.
func (d *Backend) CheckMerge(ctx context.Context, name, target string) error {
	return d.checkMergeCeiling(ctx, name, branchWrite{change: domain.BranchMerge, branch: target}, d.CeilingCaller(ctx))
}

// CheckPush reports whether a push may change ref, a full name such as
// "refs/heads/main", as far as the merge ceiling goes. The pre-receive hook calls
// it for pushes over HTTP and SSH. It runs in a process of its own, so the server
// tells it who pushes.
func (d *Backend) CheckPush(ctx context.Context, name, ref string, caller domain.CeilingCaller) error {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok {
		return nil
	}
	return d.checkMergeCeiling(ctx, name, branchWrite{change: domain.BranchPush, branch: branch}, caller)
}

// checkUpstreamURLChange refuses to point a repository at another upstream unless
// a person does it, if its ceiling limits who may merge. The sync would
// otherwise bring in whatever the caller put there, without a review. That goes for
// Leads too: they may merge, but not choose what the main branch follows.
func (d *Backend) checkUpstreamURLChange(ctx context.Context, repo *domain.Repo) error {
	if repo.MergeCeiling == domain.MergeCeilingUnset || d.CallerIsPerson(ctx) {
		return nil
	}
	return &domain.MergeCeilingError{Reason: "Only a person may change the upstream of this repository, because of its merge policy."}
}

// checkProjectChange refuses to link a repository to another project, or to none,
// unless a person does it, if its ceiling limits who may merge. An agent could
// otherwise choose a project that it leads, and then merge as its Lead.
func (d *Backend) checkProjectChange(ctx context.Context, repo *domain.Repo) error {
	if repo.MergeCeiling == domain.MergeCeilingUnset || d.CallerIsPerson(ctx) {
		return nil
	}
	return &domain.MergeCeilingError{Reason: "Only a person may change the project of this repository, because of its merge policy."}
}

// SetMergeCeiling sets who may merge into a repository, if its revision is still
// expected. The caller checks the rights. It returns the repository as it is now.
func (d *Backend) SetMergeCeiling(ctx context.Context, id int64, ceiling domain.MergeCeiling, expected int64) (*domain.Repo, error) {
	var before, after *domain.Repo
	err := d.store.Transaction(ctx, func(tx domain.Store) error {
		var err error
		if before, err = tx.GetRepoByID(ctx, id); err != nil {
			return err
		}
		if ceiling != domain.MergeCeilingUpstream {
			switch _, err := tx.GetContribution(ctx, id); {
			case err == nil:
				return &domain.MergeCeilingError{Reason: "The repository contributes through a fork, so only the upstream maintainers merge."}
			case !errors.Is(err, domain.ErrNotFound):
				return err
			}
		}
		if err = tx.SetMergeCeiling(ctx, domain.MergeCeilingChange{
			RepoID: id, Ceiling: ceiling, ExpectedRevision: expected, At: time.Now(),
		}); err != nil {
			return err
		}
		after, err = tx.GetRepoByID(ctx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	d.cache.Delete(after.Name)
	caller, _ := domain.CallerFromContext(ctx)
	d.logger.Info("merge policy set", "audit", "merge_policy", "actor_id", caller.Subject, "actor_name", caller.Username, "repo", after.Name,
		"old", int32(before.MergeCeiling), "new", int32(after.MergeCeiling), "revision", after.MergeCeilingRevision)
	return after, nil
}
