package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Revisions is the domain.RevisionReader of Repositories. Like WorkflowTree, it asks Git
// for objects by ID only, in a fixed environment, and starts no hooks or filters.
//
// Each method, also Search, starts one process, but ResolveRef needs two for the default
// branch, and CheckReachable another one to explain why Git failed.
type Revisions struct{ Repos *Repositories }

var _ domain.RevisionReader = Revisions{}

// Git loads a file up to this size as a whole. It streams larger ones, if they aren't
// stored as a difference to another.
const streamFrom = "core.bigFileThreshold=1m"

// ResolveRef implements domain.RevisionReader.
func (g Revisions) ResolveRef(ctx context.Context, repo, ref string) (domain.Revision, error) {
	dir := g.Repos.Path(repo)
	if ref == "" {
		out, err := revisionOutput(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
		if exitCode(err) == 1 { // HEAD is a commit
			return domain.Revision{}, domain.ErrRevisionNotExist
		}
		if err != nil {
			return domain.Revision{}, err
		}
		ref = strings.TrimSuffix(out, "\n")
	}
	names, err := domain.RevisionRefs(ref)
	if err != nil {
		return domain.Revision{}, err
	}
	if len(names) == 0 {
		return domain.Revision{}, domain.ErrRevisionNotExist
	}
	// Not rev-parse, which also reads a name as other refs or as part of a commit ID. The
	// fields with a star are about what an annotated tag stands for.
	out, err := revisionOutput(ctx, dir, append([]string{
		"for-each-ref", "--format=%(refname) %(objecttype) %(objectname) %(tree) %(*objecttype) %(*objectname) %(*tree)", "--",
	}, names...)...)
	if err != nil {
		return domain.Revision{}, err
	}
	for _, name := range names {
		for line := range strings.Lines(out) {
			// A pattern also matches the refs below it: a matches a/b.
			rest, ok := strings.CutPrefix(line, name+" ")
			if !ok {
				continue
			}
			f := strings.Fields(rest)
			if len(f) == 5 && f[0] == "tag" {
				f = f[2:]
			}
			if len(f) != 3 || f[0] != "commit" {
				return domain.Revision{}, domain.ErrRevisionNotExist // a tag of a file or tree
			}
			return domain.Revision{Ref: name, Commit: f[1], Tree: f[2]}, nil
		}
	}
	return domain.Revision{}, domain.ErrRevisionNotExist
}

// revisionOutput returns what a Git command printed. Its errors keep the exit code.
func revisionOutput(ctx context.Context, dir string, args ...string) (string, error) {
	var stderr bytes.Buffer
	cmd := workflowTreeCommand(ctx, dir, args...)
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// topTree returns the tree of a commit, or domain.ErrRevisionNotExist if the ID is of
// something else.
func (o *objectReader) topTree(commit string) (string, error) {
	if !domain.ValidCommitID(commit) {
		return "", domain.ErrRevisionNotExist
	}
	id, kind, _, err := o.ask("info", commit)
	if errors.Is(err, errObjectMissing) {
		return "", domain.ErrRevisionNotExist
	}
	if err != nil {
		return "", err
	}
	// In a SHA-256 repository, 40 digits are an abbreviation.
	if id != commit || kind != "commit" {
		return "", domain.ErrRevisionNotExist
	}
	tree, _, _, err := o.ask("info", commit+"^{tree}")
	return tree, err
}

// Revision implements domain.RevisionReader.
func (g Revisions) Revision(ctx context.Context, repo, commit string) (domain.Revision, error) {
	rev := domain.Revision{Commit: commit}
	err := withObjects(ctx, g.Repos.Path(repo), func(o *objectReader) (err error) {
		rev.Tree, err = o.topTree(commit)
		return err
	})
	if err != nil {
		return domain.Revision{}, err
	}
	return rev, nil
}

// CheckReachable implements domain.RevisionReader.
func (g Revisions) CheckReachable(ctx context.Context, repo, commit string) error {
	if !domain.ValidCommitID(commit) {
		return domain.ErrRevisionNotExist
	}
	// One walk for all refs. It prints the commit unless a branch or tag reaches it.
	out, err := revisionOutput(ctx, g.Repos.Path(repo), "rev-list", "--max-count=1", commit+"^{commit}", "--not", "--branches", "--tags", "--")
	if exitCode(err) == 128 {
		// Git says the same for a commit that is missing and for a broken repository.
		if _, missing := g.Revision(ctx, repo, commit); missing != nil {
			return missing
		}
	}
	if err != nil {
		return err
	}
	if out != "" {
		return domain.ErrRevisionNotExist
	}
	return nil
}

// revisionWalk reads the trees of one commit and counts their entries.
type revisionWalk struct {
	o *objectReader
	// left is how many entries may still be read.
	left int
}

// find returns the entry at a path, or the top tree for "".
func (w *revisionWalk) find(top, path string) (rawEntry, error) {
	at := rawEntry{mode: domain.GitModeDirectory, id: top}
	if path == "" {
		return at, nil
	}
	for part := range strings.SplitSeq(path, "/") {
		if at.mode != domain.GitModeDirectory {
			return rawEntry{}, domain.ErrFileNotFound
		}
		var next *rawEntry
		err := w.o.tree(at.id, func(e rawEntry) error {
			if w.left == 0 {
				return domain.ErrRevisionLimit
			}
			w.left--
			if e.name != part {
				return nil
			}
			next = &e
			return errStopTree
		})
		if err != nil {
			return rawEntry{}, err
		}
		if next == nil {
			return rawEntry{}, domain.ErrFileNotFound
		}
		at = *next
	}
	return at, nil
}

// at finds a path in a commit, and runs fn there.
func (g Revisions) at(ctx context.Context, repo, commit, path string, lim domain.RevisionLimits, fn func(w *revisionWalk, top string, e rawEntry) error) error {
	return withObjects(ctx, g.Repos.Path(repo), func(o *objectReader) error {
		top, err := o.topTree(commit)
		if err != nil {
			return err
		}
		w := &revisionWalk{o: o, left: lim.Entries}
		e, err := w.find(top, path)
		if err != nil {
			return err
		}
		return fn(w, top, e)
	}, "-c", streamFrom)
}

// ReadTree implements domain.RevisionReader.
func (g Revisions) ReadTree(ctx context.Context, repo, commit, dir string, skip, n int, lim domain.RevisionLimits) (*domain.RevisionTreePage, error) {
	if dir != "" && !domain.ValidRevisionPath([]byte(dir)) || skip < 0 || n < 1 {
		return nil, domain.ErrRevisionRequest
	}
	var page *domain.RevisionTreePage
	err := g.at(ctx, repo, commit, dir, lim, func(w *revisionWalk, top string, e rawEntry) error {
		if e.mode != domain.GitModeDirectory {
			return domain.ErrNotDirectory
		}
		page = &domain.RevisionTreePage{Tree: top}
		var found []rawEntry
		at := 0
		err := w.o.tree(e.id, func(e rawEntry) error {
			switch {
			case at == w.left && at < skip, len(e.name) > domain.MaxRevisionPath:
				return domain.ErrRevisionLimit
			case at == w.left:
				page.Truncated = true
				return errStopTree
			case len(found) == n:
				page.More = true
				return errStopTree
			case at >= skip:
				found = append(found, e)
			}
			at++
			return nil
		})
		if err != nil {
			return err
		}
		if at < skip {
			return domain.ErrRevisionRequest // no page starts there
		}
		for _, raw := range found {
			sized, err := w.o.entry(raw.name, raw)
			if err != nil {
				return err
			}
			page.Entries = append(page.Entries, domain.RevisionTreeEntry{Name: raw.name, Mode: raw.mode, ID: raw.id, Size: sized.Size})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

// ReadFile implements domain.RevisionReader.
func (g Revisions) ReadFile(ctx context.Context, repo, commit, path string, offset int64, maxBytes int, lim domain.RevisionLimits) (*domain.RevisionFileWindow, error) {
	if !domain.ValidRevisionPath([]byte(path)) {
		return nil, domain.ErrRevisionRequest
	}
	var out *domain.RevisionFileWindow
	err := g.at(ctx, repo, commit, path, lim, func(w *revisionWalk, _ string, e rawEntry) error {
		if !e.mode.Regular() {
			return domain.ErrNotBlob
		}
		size, err := w.o.blobSize(e.id)
		if err != nil {
			return err
		}
		n, err := lim.Window(size, offset, maxBytes)
		if err != nil {
			return err
		}
		out = &domain.RevisionFileWindow{ID: e.id, Size: size}
		out.Content, out.Binary, err = w.o.window(e.id, offset, n)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// StreamFile implements domain.RevisionReader.
func (g Revisions) StreamFile(ctx context.Context, repo, commit, path string, lim domain.RevisionLimits, send func(domain.RevisionFile) error) error {
	if !domain.ValidRevisionPath([]byte(path)) {
		return domain.ErrRevisionRequest
	}
	return g.at(ctx, repo, commit, path, lim, func(w *revisionWalk, _ string, e rawEntry) error {
		if !e.mode.Regular() {
			return domain.ErrNotBlob
		}
		// Before Git starts to load the file.
		size, err := w.o.blobSize(e.id)
		if err != nil {
			return err
		}
		if size > lim.Download {
			return domain.ErrRevisionLimit
		}
		if _, _, _, err := w.o.ask("contents", e.id); err != nil {
			return err
		}
		// As in window: without more commands, Git ends if the file is too short.
		if err := w.o.in.Close(); err != nil {
			return err
		}
		return send(domain.RevisionFile{ID: e.id, Size: size, Content: io.LimitReader(w.o.out, size)})
	})
}

// window returns n bytes of a blob and whether its start looks binary. It reads no further
// than it must, so the reader can't be used any more.
func (o *objectReader) window(id string, offset, n int64) (content []byte, isBinary bool, err error) {
	_, kind, size, err := o.ask("contents", id)
	if err != nil {
		return nil, false, err
	}
	// Git doesn't notice if a file is shorter than it says, and then waits for a command.
	// Without more of them it ends, and so does what can be read here.
	if err := o.in.Close(); err != nil {
		return nil, false, err
	}
	if kind != "blob" || size < offset+n {
		return nil, false, fmt.Errorf("%s is a %s of %d bytes", id, kind, size)
	}
	start := make([]byte, min(size, domain.BinarySniffBytes))
	if _, err := io.ReadFull(o.out, start); err != nil {
		return nil, false, noEOF(err)
	}
	isBinary = bytes.IndexByte(start, 0) >= 0
	content = make([]byte, n)
	if n == 0 {
		return content, isBinary, nil
	}
	rest := io.MultiReader(bytes.NewReader(start), o.out)
	if _, err := io.CopyN(io.Discard, rest, offset); err != nil {
		return nil, false, noEOF(err)
	}
	if _, err := io.ReadFull(rest, content); err != nil {
		return nil, false, noEOF(err)
	}
	return content, isBinary, nil
}
