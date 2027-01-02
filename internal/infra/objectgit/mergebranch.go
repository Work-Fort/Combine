package objectgit

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// IsMergeable implements domain.GitRepository.
func (r *Repository) IsMergeable(ctx context.Context, base, head string) (bool, error) {
	o, ids, err := r.atCommits(ctx, base, head)
	if err != nil {
		return false, err
	}
	defer o.close()
	_, err = o.mergeCommits(ids[0], ids[1])
	if errors.Is(err, domain.ErrMergeConflict) {
		return false, nil
	}
	return err == nil, err
}

// branchMerge is a merge of a branch into another while it is made.
type branchMerge struct {
	r *Repository
	o *objects

	baseRef, headRef string
	base, head       *node
	// pinned is the commit that the caller wants head to be at, or empty.
	pinned string
}

// startMerge reads where both branches are. The caller closes the objects.
func (r *Repository) startMerge(ctx context.Context, base, head, headSHA string) (*branchMerge, error) {
	m := &branchMerge{r: r, baseRef: "refs/heads/" + base, headRef: "refs/heads/" + head, pinned: headSHA}
	baseID, err := r.refID(ctx, m.baseRef)
	if err != nil {
		return nil, fmt.Errorf("resolve base: %w", err)
	}
	headID, err := r.refID(ctx, m.headRef)
	if err != nil {
		return nil, fmt.Errorf("resolve head: %w", err)
	}
	if headSHA != "" && !strings.EqualFold(headSHA, headID) {
		return nil, &domain.HeadMovedError{Expected: headSHA, Actual: headID}
	}
	if m.o, err = r.objects(ctx); err != nil {
		return nil, err
	}
	for _, b := range []struct {
		id string
		to **node
	}{{baseID, &m.base}, {headID, &m.head}} {
		id, err := parseID(b.id)
		if err == nil {
			*b.to, err = m.o.node(id)
		}
		if err != nil {
			m.o.close()
			return nil, err
		}
	}
	return m, nil
}

// MergeBranches implements domain.GitRepository.
func (r *Repository) MergeBranches(ctx context.Context, base, head, headSHA, message string) (*domain.MergeResult, error) {
	return r.mergeInto(ctx, base, head, headSHA, message, false)
}

// SquashBranches implements domain.GitRepository.
func (r *Repository) SquashBranches(ctx context.Context, base, head, headSHA, message string) (*domain.MergeResult, error) {
	return r.mergeInto(ctx, base, head, headSHA, message, true)
}

// mergeInto adds one commit to base. It has head as its second parent, unless squash is set.
func (r *Repository) mergeInto(ctx context.Context, base, head, headSHA, message string, squash bool) (*domain.MergeResult, error) {
	m, err := r.startMerge(ctx, base, head, headSHA)
	if err != nil {
		return nil, err
	}
	defer m.o.close()
	tree, err := m.o.mergeCommits(m.base.id, m.head.id)
	if err != nil {
		return nil, fmt.Errorf("merge %s into %s: %w", head, base, err)
	}
	parents := []OID{m.base.id}
	if !squash {
		parents = append(parents, m.head.id)
	}
	if message != "" && !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	who := combineIdentity(r.s.now())
	commit, err := m.o.addCommit(tree, parents, who, who, message)
	if err != nil {
		return nil, err
	}
	return m.finish(ctx, commit, tree)
}

// RebaseBranches implements domain.GitRepository. Commits keep their author and message. If
// base has nothing that head lacks, they stay the same commits.
func (r *Repository) RebaseBranches(ctx context.Context, base, head, headSHA string) (*domain.MergeResult, error) {
	m, err := r.startMerge(ctx, base, head, headSHA)
	if err != nil {
		return nil, err
	}
	o := m.o
	defer o.close()
	forward, err := o.isAncestor(m.base.id, m.head.id)
	if err != nil {
		return nil, err
	}
	if forward {
		return m.finish(ctx, m.head.id, m.head.tree)
	}
	commits, err := o.toReplay(m.base.id, m.head.id)
	if err != nil {
		return nil, err
	}
	if len(commits) == 0 {
		return nil, fmt.Errorf("rebase: no commits to replay from %s onto %s", head, base)
	}
	current, tree := m.base.id, m.base.tree
	for _, id := range commits {
		c, err := o.commitText(id)
		if err != nil {
			return nil, err
		}
		if len(c.parents) != 1 {
			return nil, fmt.Errorf("rebase: commit %s has %d parents", id, len(c.parents))
		}
		parent, err := o.node(c.parents[0])
		if err != nil {
			return nil, err
		}
		next, err := o.mergeTrees(parent.tree, tree, c.tree, false)
		if err != nil {
			return nil, fmt.Errorf("rebase: replay %s: %w", id, err)
		}
		if next == tree {
			continue // base has the change already
		}
		c.toUTF8()
		message := strings.TrimRight(c.message, "\n") + "\n"
		if current, err = o.addCommit(next, []OID{current}, c.author, combineIdentity(r.s.now()), message); err != nil {
			return nil, fmt.Errorf("rebase: replay %s: %w", id, err)
		}
		tree = next
	}
	if current == m.base.id {
		return nil, fmt.Errorf("rebase: all commits from %s are already in %s", head, base)
	}
	return m.finish(ctx, current, tree)
}

// finish moves base to a commit, and publishes what the repository lacks of it.
func (m *branchMerge) finish(ctx context.Context, commit, tree OID) (*domain.MergeResult, error) {
	updates := []domain.GitRefUpdate{{Name: m.baseRef, Old: m.base.id.String(), New: commit.String()}}
	if m.pinned != "" && m.headRef != m.baseRef {
		// This changes nothing, but fails if head moved in the meantime.
		updates = append(updates, domain.GitRefUpdate{Name: m.headRef, Old: m.head.id.String(), New: m.head.id.String()})
	}
	err := m.r.publish(ctx, m.o, commit, updates)
	var conflict *domain.GitRefConflictError
	if errors.As(err, &conflict) && conflict.Name == m.headRef && m.headRef != m.baseRef {
		return nil, &domain.HeadMovedError{Expected: m.pinned, Actual: conflict.Actual}
	}
	if err != nil {
		return nil, err
	}
	return &domain.MergeResult{MergeCommit: commit.String(), TreeHash: tree.String()}, nil
}
