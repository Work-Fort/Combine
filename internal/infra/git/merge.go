package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// MergeBase returns the merge-base commit hash between two refs.
func (r *Repository) MergeBase(base, head string) (string, error) {
	return r.gitOutput(context.Background(), nil, "merge-base", "--end-of-options", base, head)
}

// DiffBranches returns the diff between two branches (from merge-base to head).
func (r *Repository) DiffBranches(base, head string) (*Diff, error) {
	baseRef := "refs/heads/" + base
	headRef := "refs/heads/" + head
	mergeBase, err := r.MergeBase(baseRef, headRef)
	if err != nil {
		return nil, fmt.Errorf("merge base: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	cmd := internalCommand(ctx, r.Path, "diff", "--full-index", "-M", "--no-color", "--no-ext-diff", "--no-textconv",
		"--src-prefix=a/", "--dst-prefix=b/", "--end-of-options", mergeBase, headRef, "--")
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("diff: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("diff: %w", err)
	}
	diff, perr := parseDiff(stdout)
	if perr != nil {
		cancel() // the rest isn't needed
	}
	werr := cmd.Wait()
	if perr != nil {
		return nil, fmt.Errorf("parse diff: %w", perr)
	}
	if werr != nil {
		return nil, fmt.Errorf("diff: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return diff, nil
}

// PatchBetween returns DiffBranches as text.
func (r *Repository) PatchBetween(base, head string) (string, error) {
	diff, err := r.DiffBranches(base, head)
	if err != nil {
		return "", err
	}
	return diff.Patch(), nil
}

// CommitsBetween returns commits between merge-base and head (reverse chronological).
func (r *Repository) CommitsBetween(base, head string) ([]domain.CommitInfo, error) {
	baseRef := "refs/heads/" + base
	headRef := "refs/heads/" + head
	mergeBase, err := r.MergeBase(baseRef, headRef)
	if err != nil {
		return nil, fmt.Errorf("merge base: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	commits, err := r.rawCommits(ctx, mergeBase+".."+headRef, 0)
	if err != nil {
		return nil, err
	}
	out := make([]domain.CommitInfo, len(commits))
	for i, c := range commits {
		out[i] = domain.CommitInfo{
			SHA: c.id, ShortSHA: c.id[:7], Message: c.message, Parents: c.parents,
			Author: c.author.Name, AuthorEmail: c.author.Email, Date: c.author.When,
		}
	}
	return out, nil
}

// IsMergeable checks if head can be cleanly merged into base using git merge-tree.
// Requires Git >= 2.38.
func (r *Repository) IsMergeable(ctx context.Context, base, head string) (bool, error) {
	cmd := internalCommand(ctx, r.Path, "merge-tree", "--write-tree", base, head)
	err := cmd.Run()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			if exitErr.ExitCode() == 1 {
				return false, nil
			}
		}
		return false, fmt.Errorf("merge-tree: %w", err)
	}
	return true, nil
}

// pinnedHead returns the commit of branch head. It returns a domain.HeadMovedError if
// headSHA is not empty and the branch is at another commit.
func (r *Repository) pinnedHead(head, headSHA string) (string, error) {
	hash, err := r.RefID("refs/heads/" + head)
	if err != nil {
		return "", fmt.Errorf("resolve head: %w", err)
	}
	if headSHA != "" && !strings.EqualFold(hash, headSHA) {
		return "", &domain.HeadMovedError{Expected: headSHA, Actual: hash}
	}
	return hash, nil
}

// MergeBranches performs a merge commit of head into base on a bare repo. Unless
// headSHA is empty, head must be at that commit; so for the other two methods.
func (r *Repository) MergeBranches(ctx context.Context, base, head, headSHA, message string) (*domain.MergeResult, error) {
	baseRef := "refs/heads/" + base

	baseHash, err := r.RefID(baseRef)
	if err != nil {
		return nil, fmt.Errorf("resolve base: %w", err)
	}
	headHash, err := r.pinnedHead(head, headSHA)
	if err != nil {
		return nil, err
	}

	mtCmd := internalCommand(ctx, r.Path, "merge-tree", "--write-tree", baseHash, headHash)
	out, err := mtCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("merge-tree failed (conflicts?): %w: %s", err, out)
	}
	treeHash := strings.TrimSpace(string(out))

	mergeCommit, err := r.commitTree(ctx, treeHash, []string{baseHash, headHash}, message)
	if err != nil {
		return nil, err
	}

	if err := r.UpdateRefCAS(ctx, baseRef, mergeCommit, baseHash); err != nil {
		return nil, err
	}

	return &domain.MergeResult{
		MergeCommit: mergeCommit,
		TreeHash:    treeHash,
	}, nil
}

// SquashBranches squashes head into base on a bare repo.
func (r *Repository) SquashBranches(ctx context.Context, base, head, headSHA, message string) (*domain.MergeResult, error) {
	baseRef := "refs/heads/" + base

	baseHash, err := r.RefID(baseRef)
	if err != nil {
		return nil, fmt.Errorf("resolve base: %w", err)
	}
	headHash, err := r.pinnedHead(head, headSHA)
	if err != nil {
		return nil, err
	}

	mtCmd := internalCommand(ctx, r.Path, "merge-tree", "--write-tree", baseHash, headHash)
	out, err := mtCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("merge-tree failed: %w: %s", err, out)
	}
	treeHash := strings.TrimSpace(string(out))

	squashCommit, err := r.commitTree(ctx, treeHash, []string{baseHash}, message)
	if err != nil {
		return nil, err
	}

	if err := r.UpdateRefCAS(ctx, baseRef, squashCommit, baseHash); err != nil {
		return nil, err
	}

	return &domain.MergeResult{
		MergeCommit: squashCommit,
		TreeHash:    treeHash,
	}, nil
}

func (r *Repository) commitTree(ctx context.Context, treeHash string, parents []string, message string) (string, error) {
	args := make([]string, 0, 4+2*len(parents))
	args = append(args, "commit-tree", treeHash)
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	args = append(args, "-m", message)

	cmd := internalCommand(ctx, r.Path, args...)
	cmd.Env = append(cmd.Env,
		"GIT_AUTHOR_NAME=Combine",
		"GIT_AUTHOR_EMAIL=combine@localhost",
		"GIT_COMMITTER_NAME=Combine",
		"GIT_COMMITTER_EMAIL=combine@localhost",
	)
	commitOut, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("commit-tree: %w: %s", err, commitOut)
	}
	return strings.TrimSpace(string(commitOut)), nil
}

// UpdateRefCAS atomically updates refName from oldHash to newHash using Git's
// compare-and-swap update-ref semantics (use domain.ZeroOID to require non-existence),
// returning domain.ErrRefConflict if the ref moved concurrently or its lock is contended.
func (r *Repository) UpdateRefCAS(ctx context.Context, refName, newHash, oldHash string) error {
	cmd := internalCommand(ctx, r.Path, "update-ref", refName, newHash, oldHash)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}

	trimmed := strings.TrimSpace(string(out))
	lower := strings.ToLower(trimmed)
	for _, marker := range []string{
		"cannot lock ref",
		"expected",
		"is at",
		"stale",
		"lock",
		"failed to update ref",
	} {
		if strings.Contains(lower, marker) {
			return fmt.Errorf("%w: %s", domain.ErrRefConflict, trimmed)
		}
	}

	if cur, curErr := r.RefID(refName); curErr == nil && cur != oldHash {
		return fmt.Errorf("%w: ref %s moved from %s to %s", domain.ErrRefConflict, refName, oldHash, cur)
	}

	return fmt.Errorf("update-ref: %w: %s", err, trimmed)
}

// DeleteRefCAS atomically deletes refName if it still points to oldHash
// (git update-ref -d <ref> <oldHash>), returning domain.ErrRefConflict if the ref
// moved concurrently, is missing, or its lock is contended.
func (r *Repository) DeleteRefCAS(ctx context.Context, refName, oldHash string) error {
	if oldHash == "" || domain.IsZeroHash(oldHash) {
		return fmt.Errorf("%w: delete of %s needs the expected old hash", domain.ErrRefConflict, refName)
	}
	cmd := internalCommand(ctx, r.Path, "update-ref", "-d", refName, oldHash)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	trimmed := strings.TrimSpace(string(out))
	if cur, curErr := r.RefID(refName); curErr != nil || cur != oldHash {
		return fmt.Errorf("%w: ref %s is no longer at %s: %s", domain.ErrRefConflict, refName, oldHash, trimmed)
	}
	lower := strings.ToLower(trimmed)
	for _, marker := range []string{"cannot lock ref", "lock", "expected", "is at"} {
		if strings.Contains(lower, marker) {
			return fmt.Errorf("%w: %s", domain.ErrRefConflict, trimmed)
		}
	}
	return fmt.Errorf("update-ref -d: %w: %s", err, trimmed)
}

// RebaseBranches replays head commits onto base on a bare repo, preserving
// each commit's author, author date, and message (conventional-commit history
// stays intact for semver tooling). When base is already an ancestor of head
// the base ref is fast-forwarded, so commit hashes are kept as-is. Merge
// commits in base..head are dropped, as with a default `git rebase`.
func (r *Repository) RebaseBranches(ctx context.Context, base, head, headSHA string) (*domain.MergeResult, error) {
	baseRef := "refs/heads/" + base

	baseHash, err := r.RefID(baseRef)
	if err != nil {
		return nil, fmt.Errorf("resolve base: %w", err)
	}
	headHash, err := r.pinnedHead(head, headSHA)
	if err != nil {
		return nil, err
	}

	if isAncestor, err := r.isAncestor(ctx, baseHash, headHash); err != nil {
		return nil, err
	} else if isAncestor {
		treeHash, err := r.gitOutput(ctx, nil, "rev-parse", headHash+"^{tree}")
		if err != nil {
			return nil, err
		}
		if err := r.UpdateRefCAS(ctx, baseRef, headHash, baseHash); err != nil {
			return nil, err
		}
		return &domain.MergeResult{MergeCommit: headHash, TreeHash: treeHash}, nil
	}

	revs, err := r.gitOutput(ctx, nil, "rev-list", "--reverse", "--topo-order", "--no-merges", baseHash+".."+headHash)
	if err != nil {
		return nil, err
	}
	commits := strings.Fields(revs)
	if len(commits) == 0 {
		return nil, fmt.Errorf("rebase: no commits to replay from %s onto %s", head, base)
	}

	current := baseHash
	var treeHash string
	for _, c := range commits {
		meta, err := r.gitOutput(ctx, nil, "show", "-s", "--format=%P%x00%an%x00%ae%x00%aI", c)
		if err != nil {
			return nil, err
		}
		fields := strings.SplitN(meta, "\x00", 4)
		if len(fields) != 4 {
			return nil, fmt.Errorf("rebase: unexpected commit metadata for %s", c)
		}
		parents := strings.Fields(fields[0])
		if len(parents) != 1 {
			return nil, fmt.Errorf("rebase: commit %s has %d parents", c, len(parents))
		}

		treeHash, err = r.gitOutput(ctx, nil, "merge-tree", "--write-tree", "--merge-base="+parents[0], current, c)
		if err != nil {
			return nil, fmt.Errorf("rebase: conflict replaying %s: %w", c, err)
		}
		// merge-tree prints the tree first; anything after is conflict info.
		treeHash = strings.Fields(treeHash)[0]

		curTree, err := r.gitOutput(ctx, nil, "rev-parse", current+"^{tree}")
		if err != nil {
			return nil, err
		}
		if treeHash == curTree {
			// Change already present upstream; skip like git rebase does.
			continue
		}

		message, err := r.gitOutput(ctx, nil, "show", "-s", "--format=%B", c)
		if err != nil {
			return nil, err
		}
		next, err := r.gitOutputStdin(ctx, []string{
			"GIT_AUTHOR_NAME=" + fields[1],
			"GIT_AUTHOR_EMAIL=" + fields[2],
			"GIT_AUTHOR_DATE=" + fields[3],
			"GIT_COMMITTER_NAME=Combine",
			"GIT_COMMITTER_EMAIL=combine@localhost",
		}, message+"\n", "commit-tree", treeHash, "-p", current, "-F", "-")
		if err != nil {
			return nil, fmt.Errorf("rebase: commit-tree for %s: %w", c, err)
		}
		current = next
	}

	if current == baseHash {
		return nil, fmt.Errorf("rebase: all commits from %s are already in %s", head, base)
	}
	if err := r.UpdateRefCAS(ctx, baseRef, current, baseHash); err != nil {
		return nil, err
	}
	return &domain.MergeResult{MergeCommit: current, TreeHash: treeHash}, nil
}

func (r *Repository) isAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	cmd := internalCommand(ctx, r.Path, "merge-base", "--is-ancestor", ancestor, descendant)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor: %w: %s", err, out)
}

func (r *Repository) gitOutput(ctx context.Context, env []string, args ...string) (string, error) {
	return r.gitOutputStdin(ctx, env, "", args...)
}

func (r *Repository) gitOutputStdin(ctx context.Context, env []string, stdin string, args ...string) (string, error) {
	cmd := internalCommand(ctx, r.Path, args...)
	cmd.Env = append(cmd.Env, env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s %s", args[0], err, strings.TrimSpace(string(out)), strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}
