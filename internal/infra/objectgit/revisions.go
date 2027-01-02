package objectgit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Revisions is the domain.RevisionReader of Repositories. Each call reads the packs that
// were live when it began, so a push in the meantime changes nothing.
type Revisions struct{ Repos *Repositories }

var _ domain.RevisionReader = Revisions{}

// revisionObjects are objects for the domain, which has IDs as text.
type revisionObjects struct{ *objects }

var _ domain.RevisionObjects = revisionObjects{}

func parseID(id string) (OID, error) {
	oid, ok := ParseOID(id)
	if !ok {
		return oid, fmt.Errorf("invalid object ID %q", id)
	}
	return oid, nil
}

// TopTree implements domain.RevisionObjects.
func (o revisionObjects) TopTree(commit string) (string, error) {
	if !domain.ValidCommitID(commit) {
		return "", domain.ErrRevisionNotExist
	}
	id, _ := ParseOID(commit)
	n, err := o.node(id)
	if missing(err) {
		return "", domain.ErrRevisionNotExist
	}
	if err != nil {
		return "", err
	}
	return n.tree.String(), nil
}

// Tree implements domain.RevisionObjects.
func (o revisionObjects) Tree(id string, fn func(domain.GitTreeEntry) (bool, error)) error {
	oid, err := parseID(id)
	if err != nil {
		return err
	}
	data, err := o.read(oid, Tree)
	if err != nil {
		return err
	}
	defer o.done(data)
	return eachEntry(data, func(e treeEntry) (bool, error) {
		stop, err := fn(domain.GitTreeEntry{Mode: e.mode, Name: e.name, ID: e.id.String()})
		return !stop, err
	})
}

// BlobSize implements domain.RevisionObjects.
func (o revisionObjects) BlobSize(id string) (int64, error) {
	oid, err := parseID(id)
	if err != nil {
		return 0, err
	}
	return o.blobSize(oid)
}

// Blob implements domain.RevisionObjects.
func (o revisionObjects) Blob(id string, limit int64) ([]byte, error) {
	size, err := o.BlobSize(id)
	if err != nil {
		return nil, err
	}
	if size > limit {
		return nil, fmt.Errorf("%w: %s has %d bytes", domain.ErrGitLimit, id, size)
	}
	oid, _ := ParseOID(id)
	data, err := o.read(oid, Blob)
	if err == nil {
		// The caller has one file at a time, and its limit is small.
		o.done(data)
	}
	return data, err
}

// Window implements domain.RevisionObjects.
func (o revisionObjects) Window(id string, offset, n int64) (content []byte, binary bool, err error) {
	oid, err := parseID(id)
	if err != nil {
		return nil, false, err
	}
	in, size, free, err := o.blobReader(oid)
	if err != nil {
		return nil, false, err
	}
	defer free()
	start := make([]byte, min(size, domain.BinarySniffBytes))
	if _, err := io.ReadFull(in, start); err != nil {
		return nil, false, noEOF(err)
	}
	content = make([]byte, n)
	if n > 0 {
		in = io.MultiReader(bytes.NewReader(start), in)
		if _, err := io.CopyN(io.Discard, in, offset); err != nil {
			return nil, false, noEOF(err)
		}
		if _, err := io.ReadFull(in, content); err != nil {
			return nil, false, noEOF(err)
		}
	}
	return content, isBinary(start), nil
}

// noEOF is for places where a file must not end.
func noEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// read returns the objects that a repository has now.
func (g Revisions) read(ctx context.Context, repo string) (revisionObjects, error) {
	r, _, err := g.Repos.open(ctx, repo)
	if err != nil {
		return revisionObjects{}, err
	}
	o, err := r.objects(ctx)
	return revisionObjects{o}, err
}

// ResolveRef implements domain.RevisionReader.
func (g Revisions) ResolveRef(ctx context.Context, repo, ref string) (domain.Revision, error) {
	r, state, err := g.Repos.open(ctx, repo)
	if err != nil {
		return domain.Revision{}, err
	}
	if ref == "" {
		ref = state.HeadTarget
	}
	names, err := domain.RevisionRefs(ref)
	if err != nil {
		return domain.Revision{}, err
	}
	for _, name := range names {
		target, err := r.refID(ctx, name)
		if errors.Is(err, domain.ErrReferenceNotExist) {
			continue
		}
		if err != nil {
			return domain.Revision{}, err
		}
		o, err := r.objects(ctx)
		if err != nil {
			return domain.Revision{}, err
		}
		defer o.close()
		id, err := parseID(target)
		if err != nil {
			return domain.Revision{}, err
		}
		// A missing object would be a fault, and not a ref that doesn't exist.
		id, t, err := o.peel(id)
		if err != nil {
			return domain.Revision{}, fmt.Errorf("ref %s: %w", name, err)
		}
		if t != Commit {
			return domain.Revision{}, domain.ErrRevisionNotExist // a tag of a file or tree
		}
		n, err := o.node(id)
		if err != nil {
			return domain.Revision{}, err
		}
		return domain.Revision{Ref: name, Commit: n.id.String(), Tree: n.tree.String()}, nil
	}
	return domain.Revision{}, domain.ErrRevisionNotExist
}

// Revision implements domain.RevisionReader.
func (g Revisions) Revision(ctx context.Context, repo, commit string) (domain.Revision, error) {
	o, err := g.read(ctx, repo)
	if err != nil {
		return domain.Revision{}, err
	}
	defer o.close()
	tree, err := o.TopTree(commit)
	if err != nil {
		return domain.Revision{}, err
	}
	return domain.Revision{Commit: commit, Tree: tree}, nil
}

// CheckReachable implements domain.RevisionReader.
func (g Revisions) CheckReachable(ctx context.Context, repo, commit string) error {
	r, _, err := g.Repos.open(ctx, repo)
	if err != nil {
		return err
	}
	if !domain.ValidCommitID(commit) {
		return domain.ErrRevisionNotExist
	}
	refs, err := g.Repos.store.ListGitRefs(ctx, r.id)
	if err != nil {
		return err
	}
	o, err := r.objects(ctx)
	if err != nil {
		return err
	}
	defer o.close()
	id, _ := ParseOID(commit)
	n, err := o.commit(id)
	if err != nil {
		return err
	}
	var tips []OID
	for _, ref := range refs {
		if !strings.HasPrefix(ref.Name, "refs/heads/") && !strings.HasPrefix(ref.Name, "refs/tags/") {
			continue
		}
		tip, err := parseID(ref.OID)
		if err != nil {
			return err
		}
		tip, t, err := o.peel(tip)
		if err != nil {
			return fmt.Errorf("ref %s: %w", ref.Name, err)
		}
		if tip == n.id {
			return nil
		}
		if t == Commit {
			tips = append(tips, tip)
		}
	}
	// One walk for all refs. It finds the commit unless one of them reaches it.
	reached := true
	err = o.walkHistory([]OID{n.id}, tips, nil, func(found *node) (bool, error) {
		reached = false
		return false, nil
	})
	if err == nil && !reached {
		return domain.ErrRevisionNotExist
	}
	return err
}

// ReadTree implements domain.RevisionReader.
func (g Revisions) ReadTree(ctx context.Context, repo, commit, dir string, skip, n int, lim domain.RevisionLimits) (*domain.RevisionTreePage, error) {
	o, err := g.read(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer o.close()
	return domain.ReadRevisionTree(o, commit, dir, skip, n, lim)
}

// ReadFile implements domain.RevisionReader.
func (g Revisions) ReadFile(ctx context.Context, repo, commit, path string, offset int64, maxBytes int, lim domain.RevisionLimits) (*domain.RevisionFileWindow, error) {
	o, err := g.read(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer o.close()
	return domain.ReadRevisionFile(o, commit, path, offset, maxBytes, lim)
}

// StreamFile implements domain.RevisionReader.
func (g Revisions) StreamFile(ctx context.Context, repo, commit, path string, lim domain.RevisionLimits, send func(domain.RevisionFile) error) error {
	o, err := g.read(ctx, repo)
	if err != nil {
		return err
	}
	defer o.close()
	id, size, err := domain.FindRevisionFile(o, commit, path, lim)
	if err != nil {
		return err
	}
	if size > lim.Download {
		return domain.ErrRevisionLimit
	}
	oid, err := parseID(id)
	if err != nil {
		return err
	}
	in, _, free, err := o.blobReader(oid)
	if err != nil {
		return err
	}
	defer free()
	return send(domain.RevisionFile{ID: id, Size: size, Content: in})
}

// Search implements domain.RevisionReader.
func (g Revisions) Search(ctx context.Context, repo, commit string, q domain.RevisionSearch, after domain.RevisionCursor, n int, lim domain.RevisionLimits) (*domain.RevisionSearchPage, error) {
	o, err := g.read(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer o.close()
	return domain.SearchRevision(o, commit, q, after, n, lim)
}
