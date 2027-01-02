package domain

import (
	"bytes"
	"errors"
	"strings"
	"time"
)

// How a revision is read and searched, whatever keeps the Git objects. Adapters of
// RevisionReader only bring the objects, so that the limits are the same for all.

// GitTreeEntry is an entry as it is stored in a tree.
type GitTreeEntry struct {
	Mode     GitFileMode
	Name, ID string
}

// RevisionObjects reads the Git objects of one repository by ID, during one call.
type RevisionObjects interface {
	// TopTree returns the tree of a commit, or ErrRevisionNotExist if the ID is of
	// something else.
	TopTree(commit string) (string, error)
	// Tree calls fn for each entry of a tree, until it returns stop or an error.
	Tree(id string, fn func(GitTreeEntry) (stop bool, err error)) error
	// BlobSize returns the size of a blob without reading it.
	BlobSize(id string) (int64, error)
	// Blob returns a blob of at most limit bytes.
	Blob(id string, limit int64) ([]byte, error)
	// Window returns n bytes of a blob and whether its start looks binary. Nothing else
	// is read after it.
	Window(id string, offset, n int64) (content []byte, isBinary bool, err error)
}

// revisionWalk reads the trees of one commit and counts their entries.
type revisionWalk struct {
	o RevisionObjects
	// left is how many entries may still be read.
	left int
}

// find returns the entry at a path, or the top tree for "".
func (w *revisionWalk) find(top, path string) (GitTreeEntry, error) {
	at := GitTreeEntry{Mode: GitModeDirectory, ID: top}
	if path == "" {
		return at, nil
	}
	for part := range strings.SplitSeq(path, "/") {
		if at.Mode != GitModeDirectory {
			return GitTreeEntry{}, ErrFileNotFound
		}
		var next *GitTreeEntry
		err := w.o.Tree(at.ID, func(e GitTreeEntry) (bool, error) {
			if w.left == 0 {
				return false, ErrRevisionLimit
			}
			w.left--
			if e.Name != part {
				return false, nil
			}
			next = &e
			return true, nil
		})
		if err != nil {
			return GitTreeEntry{}, err
		}
		if next == nil {
			return GitTreeEntry{}, ErrFileNotFound
		}
		at = *next
	}
	return at, nil
}

// findInRevision finds a path in a commit.
func findInRevision(o RevisionObjects, commit, path string, lim RevisionLimits) (w *revisionWalk, top string, e GitTreeEntry, err error) {
	if top, err = o.TopTree(commit); err != nil {
		return nil, "", e, err
	}
	w = &revisionWalk{o: o, left: lim.Entries}
	e, err = w.find(top, path)
	return w, top, e, err
}

// ReadRevisionTree does what RevisionReader.ReadTree says.
func ReadRevisionTree(o RevisionObjects, commit, dir string, skip, n int, lim RevisionLimits) (*RevisionTreePage, error) {
	if dir != "" && !ValidRevisionPath([]byte(dir)) || skip < 0 || n < 1 {
		return nil, ErrRevisionRequest
	}
	w, top, e, err := findInRevision(o, commit, dir, lim)
	if err != nil {
		return nil, err
	}
	if e.Mode != GitModeDirectory {
		return nil, ErrNotDirectory
	}
	page := &RevisionTreePage{Tree: top}
	var found []GitTreeEntry
	at := 0
	err = o.Tree(e.ID, func(e GitTreeEntry) (bool, error) {
		switch {
		case at == w.left && at < skip, len(e.Name) > MaxRevisionPath:
			return false, ErrRevisionLimit
		case at == w.left:
			page.Truncated = true
			return true, nil
		case len(found) == n:
			page.More = true
			return true, nil
		case at >= skip:
			found = append(found, e)
		}
		at++
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	if at < skip {
		return nil, ErrRevisionRequest // no page starts there
	}
	for _, e := range found {
		out := RevisionTreeEntry{Name: e.Name, Mode: e.Mode, ID: e.ID}
		if e.Mode.Regular() || e.Mode == GitModeSymlink {
			if out.Size, err = o.BlobSize(e.ID); err != nil {
				return nil, err
			}
		}
		page.Entries = append(page.Entries, out)
	}
	return page, nil
}

// FindRevisionFile returns the ID and size of a regular file.
func FindRevisionFile(o RevisionObjects, commit, path string, lim RevisionLimits) (id string, size int64, err error) {
	if !ValidRevisionPath([]byte(path)) {
		return "", 0, ErrRevisionRequest
	}
	_, _, e, err := findInRevision(o, commit, path, lim)
	if err != nil {
		return "", 0, err
	}
	if !e.Mode.Regular() {
		return "", 0, ErrNotBlob
	}
	size, err = o.BlobSize(e.ID)
	return e.ID, size, err
}

// ReadRevisionFile does what RevisionReader.ReadFile says.
func ReadRevisionFile(o RevisionObjects, commit, path string, offset int64, maxBytes int, lim RevisionLimits) (*RevisionFileWindow, error) {
	id, size, err := FindRevisionFile(o, commit, path, lim)
	if err != nil {
		return nil, err
	}
	n, err := lim.Window(size, offset, maxBytes)
	if err != nil {
		return nil, err
	}
	out := &RevisionFileWindow{ID: id, Size: size}
	if out.Content, out.Binary, err = o.Window(id, offset, n); err != nil {
		return nil, err
	}
	return out, nil
}

// errStopSearch ends a search early, without an error.
var errStopSearch = errors.New("stop the search")

// revisionSearch goes through the files of one commit, in the order of its trees.
type revisionSearch struct {
	o    RevisionObjects
	q    RevisionSearch
	n    int
	lim  RevisionLimits
	page *RevisionSearchPage
	// line is the one of the cursor.
	line int
	// entries, names, files and bytes are what may still be read. names is for the names of
	// the entries, which are kept in memory.
	entries, files int
	names, bytes   int64
	end            time.Time
	// at is what was searched last, and nil as long as that is nothing new.
	at *RevisionCursor
}

// SearchRevision does what RevisionReader.Search says.
func SearchRevision(o RevisionObjects, commit string, q RevisionSearch, after RevisionCursor, n int, lim RevisionLimits) (*RevisionSearchPage, error) {
	if !q.Valid() || n < 1 || after.Line < 0 || after.Path == "" && after.Line > 0 || after.Path != "" && !ValidRevisionPath([]byte(after.Path)) {
		return nil, ErrRevisionRequest
	}
	top, err := o.TopTree(commit)
	if err != nil {
		return nil, err
	}
	s := &revisionSearch{
		o: o, q: q, n: n, lim: lim, page: &RevisionSearchPage{}, line: after.Line,
		entries: lim.Entries, files: lim.SearchFiles, names: lim.Bytes, bytes: lim.Bytes, end: time.Now().Add(lim.SearchTime),
	}
	err = s.directory(top, "", after.Path)
	if errors.Is(err, errStopSearch) {
		s.page.Next = s.at
		return s.page, nil
	}
	if err != nil {
		return nil, err
	}
	return s.page, nil
}

// limited ends the page at a limit.
func (s *revisionSearch) limited() error {
	s.page.Truncated = true
	return errStopSearch
}

// directory searches what is in a directory, whose path is empty or ends in a slash. after
// is the path of the cursor in it, or empty.
func (s *revisionSearch) directory(id, dir, after string) error {
	name, below, inside := strings.Cut(after, "/")
	// The entry of the cursor is the first one if something of it is left.
	resume := inside || after != "" && s.line > 0
	reached, full := after == "", false
	var found []GitTreeEntry
	err := s.o.Tree(id, func(e GitTreeEntry) (bool, error) {
		if s.entries == 0 || s.names < int64(len(e.Name)) {
			full = true
			return true, nil
		}
		s.entries--
		s.names -= int64(len(e.Name))
		switch {
		case after != "" && e.Name == name:
			reached, found = true, found[:0]
			if resume {
				found = append(found, e)
			}
		case reached && s.wants(dir+e.Name, e.Mode):
			found = append(found, e)
		}
		return false, nil
	})
	switch {
	case err != nil:
		return err
	case !reached && full:
		return s.limited()
	case !reached:
		return ErrRevisionRequest
	case resume && inside != (found[0].Mode == GitModeDirectory), resume && !inside && !found[0].Mode.Regular():
		return ErrRevisionRequest
	}
	for i, e := range found {
		if s.at != nil && !time.Now().Before(s.end) {
			return s.limited()
		}
		path, rest, skip := dir+e.Name, "", 0
		if i == 0 && resume {
			if rest = below; !inside {
				skip = s.line
			}
		}
		switch {
		case !ValidRevisionPath([]byte(path)) || strings.Contains(e.Name, "/"):
			s.page.Truncated = true // too long or malformed: no call can read it, and no cursor can have it
			continue
		case e.Mode == GitModeDirectory:
			err = s.directory(e.ID, path+"/", rest)
		default:
			err = s.file(e.ID, path, skip)
		}
		if err != nil {
			return err
		}
		s.at = &RevisionCursor{Path: path}
	}
	if full {
		return s.limited()
	}
	return nil
}

func (s *revisionSearch) wants(path string, mode GitFileMode) bool {
	if mode == GitModeDirectory {
		return s.q.HasFilesIn(path)
	}
	return mode.Regular() && s.q.HasFile(path)
}

// file searches a file after its first skip lines.
func (s *revisionSearch) file(id, path string, skip int) error {
	if s.files == 0 {
		return s.limited()
	}
	s.files--
	size, err := s.o.BlobSize(id)
	if err != nil {
		return err
	}
	switch {
	case size > min(s.lim.SearchFile, s.lim.Bytes):
		s.page.Truncated = true
		return nil
	case size > s.bytes:
		return s.limited()
	}
	s.bytes -= size
	content, err := s.o.Blob(id, size)
	if err != nil {
		return err
	}
	if bytes.IndexByte(content[:min(len(content), BinarySniffBytes)], 0) >= 0 {
		return nil
	}
	s.q.Lines(content, skip, func(line int, text string) bool {
		s.page.Matches = append(s.page.Matches, RevisionMatch{Path: path, Line: line, Text: text})
		if len(s.page.Matches) < s.n {
			return true
		}
		s.at, err = &RevisionCursor{Path: path, Line: line}, errStopSearch
		return false
	})
	return err
}
