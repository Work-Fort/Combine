package objectgit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ResolveCommit implements domain.GitRepository.
func (r *Repository) ResolveCommit(ctx context.Context, rev string) (string, error) {
	o, ids, err := r.atCommits(ctx, rev)
	if err != nil {
		return "", err
	}
	defer o.close()
	return ids[0].String(), nil
}

// HasCommit implements domain.GitRepository.
func (r *Repository) HasCommit(ctx context.Context, id string) bool {
	_, err := r.ResolveCommit(ctx, id)
	return err == nil
}

// IsAncestor implements domain.GitRepository.
func (r *Repository) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	o, ids, err := r.atCommits(ctx, ancestor, descendant)
	if err != nil {
		return false, err
	}
	defer o.close()
	return o.isAncestor(ids[0], ids[1])
}

// MergeBaseOf implements domain.GitRepository.
func (r *Repository) MergeBaseOf(ctx context.Context, a, b string) (string, error) {
	o, ids, err := r.atCommits(ctx, a, b)
	if err != nil {
		return "", err
	}
	defer o.close()
	bases, err := o.mergeBases(ids[0], ids[1])
	if err != nil || len(bases) == 0 {
		return "", err
	}
	return bases[0].String(), nil
}

// history returns the objects, and the commits to include and to exclude.
func (r *Repository) history(ctx context.Context, revs []string) (o *objects, include, exclude []OID, err error) {
	if len(revs) == 0 {
		revs = []string{"HEAD"}
	}
	names := make([]string, len(revs))
	for i, rev := range revs {
		names[i] = strings.TrimPrefix(rev, "^")
	}
	o, ids, err := r.atCommits(ctx, names...)
	if err != nil {
		return nil, nil, nil, err
	}
	for i, id := range ids {
		if strings.HasPrefix(revs[i], "^") {
			exclude = append(exclude, id)
		} else {
			include = append(include, id)
		}
	}
	return o, include, exclude, nil
}

// CommitLog implements domain.GitRepository.
func (r *Repository) CommitLog(ctx context.Context, revs []string, path string, skip, limit int) ([]domain.CommitInfo, error) {
	var at *treePath
	if path != "" {
		var ok bool
		if at, ok = parseTreePath(path); !ok {
			return nil, domain.ErrRevisionNotExist
		}
	}
	o, include, exclude, err := r.history(ctx, revs)
	if err != nil {
		return nil, err
	}
	defer o.close()
	commits := []domain.CommitInfo{}
	if limit == 0 {
		return commits, nil
	}
	err = o.walkHistory(include, exclude, at, func(n *node) (bool, error) {
		if skip > 0 {
			skip--
			return true, nil
		}
		c, err := o.commitInfo(n.id)
		if err != nil {
			return false, err
		}
		commits = append(commits, c)
		if err := o.mem.grow(int64(len(c.Message)) + nodeMemory); err != nil {
			return false, err
		}
		return limit < 0 || len(commits) < limit, nil
	})
	if err != nil {
		return nil, err
	}
	return commits, nil
}

// CountRevs implements domain.GitRepository.
func (r *Repository) CountRevs(ctx context.Context, revs []string) (int, error) {
	o, include, exclude, err := r.history(ctx, revs)
	if err != nil {
		return 0, err
	}
	defer o.close()
	n := 0
	err = o.walkHistory(include, exclude, nil, func(*node) (bool, error) { n++; return true, nil })
	return n, err
}

// LatestCommitTime implements domain.GitRepository.
func (r *Repository) LatestCommitTime() (time.Time, error) {
	ctx, cancel := background()
	defer cancel()
	refs, err := r.s.store.ListGitRefs(ctx, r.id)
	if err != nil {
		return time.Time{}, err
	}
	o, err := r.objects(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer o.close()
	var latest int64
	found := false
	for _, ref := range refs {
		id, _ := ParseOID(ref.OID)
		n, err := o.node(id)
		var other *wrongType
		if errors.As(err, &other) {
			continue // a tag has no such time
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("ref %s: %w", ref.Name, err)
		}
		if !found || n.time > latest {
			latest, found = n.time, true
		}
	}
	if !found {
		return time.Time{}, errors.New("the repository has no commits")
	}
	return time.Unix(latest, 0), nil
}

// sinceMergeBase returns the objects, the merge base of two branches, and the commit of the
// second one.
func (r *Repository) sinceMergeBase(ctx context.Context, base, head string) (o *objects, mergeBase, tip *node, err error) {
	o, ids, err := r.atCommits(ctx, "refs/heads/"+base, "refs/heads/"+head)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("merge base: %w", err)
	}
	bases, err := o.mergeBases(ids[0], ids[1])
	if err == nil && len(bases) == 0 {
		err = fmt.Errorf("merge base: %s and %s have no common history", base, head)
	}
	if err == nil {
		mergeBase, err = o.node(bases[0])
	}
	if err == nil {
		tip, err = o.node(ids[1])
	}
	if err != nil {
		o.close()
		return nil, nil, nil, err
	}
	return o, mergeBase, tip, nil
}

// CommitsBetween implements domain.GitRepository. Unlike CommitLog, it returns messages with
// their last line break.
func (r *Repository) CommitsBetween(base, head string) ([]domain.CommitInfo, error) {
	ctx, cancel := background()
	defer cancel()
	o, mergeBase, tip, err := r.sinceMergeBase(ctx, base, head)
	if err != nil {
		return nil, err
	}
	defer o.close()
	out := []domain.CommitInfo{}
	err = o.walkHistory([]OID{tip.id}, []OID{mergeBase.id}, nil, func(n *node) (bool, error) {
		c, err := o.commitText(n.id)
		if err != nil {
			return false, err
		}
		name, email, at, err := c.authorParts()
		if err != nil {
			return false, fmt.Errorf("author of commit %s: %w", n.id, err)
		}
		if err := o.mem.grow(int64(len(c.message)) + nodeMemory); err != nil {
			return false, err
		}
		sha := n.id.String()
		out = append(out, domain.CommitInfo{
			SHA: sha, ShortSHA: sha[:7], Message: c.message, Parents: idStrings(n.parents),
			Author: name, AuthorEmail: email, Date: time.Unix(at.Unix(), 0),
		})
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// EmptyTree implements domain.GitRepository.
func (r *Repository) EmptyTree(context.Context) (string, error) { return emptyTree.String(), nil }

// BlobLines implements domain.GitRepository.
func (r *Repository) BlobLines(ctx context.Context, commit, path string, start, end int) (*domain.BlobLines, error) {
	o, ids, err := r.at(ctx, commit)
	if errors.Is(err, domain.ErrRevisionNotExist) {
		return nil, domain.ErrFileNotFound
	}
	if err != nil {
		return nil, err
	}
	defer o.close()
	top, err := o.topTree(ids[0])
	if errors.Is(err, domain.ErrRevisionNotExist) {
		return nil, domain.ErrFileNotFound
	}
	if err != nil {
		return nil, err
	}
	p := &treePath{}
	if path != "" {
		if !domain.ValidRevisionPath([]byte(path)) {
			return nil, domain.ErrFileNotFound
		}
		p.parts = strings.Split(path, "/")
	}
	e, err := o.lookup(top, p)
	switch {
	case err != nil:
		return nil, err
	case path != "" && !e.exists():
		return nil, domain.ErrFileNotFound
	case path == "" || e.isDir() || e.mode == domain.GitModeSubmodule:
		return nil, domain.ErrNotBlob
	}
	in, _, free, err := o.blobReader(e.id)
	if err != nil {
		return nil, err
	}
	defer free()
	return domain.ReadBlobLines(in, start, end)
}

// FindPaths implements domain.GitRepository.
func (r *Repository) FindPaths(ctx context.Context, commit, query string, limit int) (paths []string, more bool, err error) {
	o, ids, err := r.at(ctx, commit)
	if err != nil {
		return nil, false, err
	}
	defer o.close()
	top, err := o.topTree(ids[0])
	if err != nil {
		return nil, false, err
	}
	query = strings.ToLower(query)
	_, err = o.eachFile(top, "", func(path string, e treeEntry) (bool, error) {
		if e.mode == domain.GitModeSubmodule || !strings.Contains(strings.ToLower(path), query) {
			return true, nil
		}
		if more = len(paths) == limit; more {
			return false, nil
		}
		paths = append(paths, path)
		return true, nil
	})
	if err != nil {
		return nil, false, err
	}
	return paths, more, nil
}

// maxLFSPointer is the size up to which a file can be a pointer.
const maxLFSPointer = 1024

// EachLFSPointer implements domain.GitRepository.
func (r *Repository) EachLFSPointer(ctx context.Context, fn func(domain.LFSPointer) error) error {
	refs, err := r.s.store.ListGitRefs(ctx, r.id)
	if err != nil {
		return err
	}
	o, err := r.objects(ctx)
	if err != nil {
		return err
	}
	defer o.close()

	seen := map[OID]bool{}
	first := func(id OID) (bool, error) {
		if seen[id] {
			return false, nil
		}
		seen[id] = true
		return true, o.mem.grow(seenMemory)
	}
	var commits []OID
	for _, ref := range refs {
		id, _ := ParseOID(ref.OID)
		id, t, err := o.peel(id)
		if err != nil {
			return fmt.Errorf("ref %s: %w", ref.Name, err)
		}
		if t == Commit {
			commits = append(commits, id)
		}
	}
	var inTree func(id OID) error
	inTree = func(id OID) error {
		if ok, err := first(id); !ok || err != nil {
			return err
		}
		entries, free, err := o.tree(id)
		if err != nil {
			return err
		}
		defer free()
		for _, e := range entries {
			switch {
			case e.isDir():
				err = inTree(e.id)
			case e.mode != domain.GitModeSubmodule:
				var unseen bool
				if unseen, err = first(e.id); err == nil && unseen {
					err = o.lfsPointer(e.id, fn)
				}
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	return o.walkHistory(commits, nil, nil, func(n *node) (bool, error) { return true, inTree(n.tree) })
}

// lfsPointer calls fn if a file is a pointer.
func (o *objects) lfsPointer(id OID, fn func(domain.LFSPointer) error) error {
	size, err := o.blobSize(id)
	if err != nil || size > maxLFSPointer {
		return err
	}
	data, err := o.read(id, Blob)
	if err != nil {
		return err
	}
	p, err := domain.ParseLFSPointer(data)
	o.done(data)
	if err != nil || !p.IsValid() {
		return nil
	}
	return fn(p)
}
