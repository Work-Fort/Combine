package git

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// errStopSearch ends a search early, without an error.
var errStopSearch = errors.New("stop the search")

// revisionSearch goes through the files of one commit, in the order of its trees.
type revisionSearch struct {
	o    *objectReader
	q    domain.RevisionSearch
	n    int
	lim  domain.RevisionLimits
	page *domain.RevisionSearchPage
	// line is the one of the cursor.
	line int
	// entries, names, files and bytes are what may still be read. names is for the names of
	// the entries, which are kept in memory.
	entries, files int
	names, bytes   int64
	end            time.Time
	// at is what was searched last, and nil as long as that is nothing new.
	at *domain.RevisionCursor
}

// Search implements domain.RevisionReader.
func (g Revisions) Search(ctx context.Context, repo, commit string, q domain.RevisionSearch, after domain.RevisionCursor, n int, lim domain.RevisionLimits) (*domain.RevisionSearchPage, error) {
	if !q.Valid() || n < 1 || after.Line < 0 || after.Path == "" && after.Line > 0 || after.Path != "" && !domain.ValidRevisionPath([]byte(after.Path)) {
		return nil, domain.ErrRevisionRequest
	}
	page := &domain.RevisionSearchPage{}
	err := withObjects(ctx, g.Repos.Path(repo), func(o *objectReader) error {
		top, err := o.topTree(commit)
		if err != nil {
			return err
		}
		s := &revisionSearch{
			o: o, q: q, n: n, lim: lim, page: page, line: after.Line,
			entries: lim.Entries, files: lim.SearchFiles, names: lim.Bytes, bytes: lim.Bytes, end: time.Now().Add(lim.SearchTime),
		}
		err = s.directory(top, "", after.Path)
		if errors.Is(err, errStopSearch) {
			page.Next = s.at
			return nil
		}
		return err
	}, "-c", streamFrom)
	if err != nil {
		return nil, err
	}
	return page, nil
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
	var found []rawEntry
	err := s.o.tree(id, func(e rawEntry) error {
		if s.entries == 0 || s.names < int64(len(e.name)) {
			full = true
			return errStopTree
		}
		s.entries--
		s.names -= int64(len(e.name))
		switch {
		case after != "" && e.name == name:
			reached, found = true, found[:0]
			if resume {
				found = append(found, e)
			}
		case reached && s.wants(dir+e.name, e.mode):
			found = append(found, e)
		}
		return nil
	})
	switch {
	case err != nil:
		return err
	case !reached && full:
		return s.limited()
	case !reached:
		return domain.ErrRevisionRequest
	case resume && inside != (found[0].mode == domain.GitModeDirectory), resume && !inside && !found[0].mode.Regular():
		return domain.ErrRevisionRequest
	}
	for i, e := range found {
		if s.at != nil && !time.Now().Before(s.end) {
			return s.limited()
		}
		path, rest, skip := dir+e.name, "", 0
		if i == 0 && resume {
			if rest = below; !inside {
				skip = s.line
			}
		}
		switch {
		case !domain.ValidRevisionPath([]byte(path)) || strings.Contains(e.name, "/"):
			s.page.Truncated = true // too long or malformed: no call can read it, and no cursor can have it
			continue
		case e.mode == domain.GitModeDirectory:
			err = s.directory(e.id, path+"/", rest)
		default:
			err = s.file(e.id, path, skip)
		}
		if err != nil {
			return err
		}
		s.at = &domain.RevisionCursor{Path: path}
	}
	if full {
		return s.limited()
	}
	return nil
}

func (s *revisionSearch) wants(path string, mode domain.GitFileMode) bool {
	if mode == domain.GitModeDirectory {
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
	size, err := s.o.blobSize(id)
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
	content, err := s.o.blob(id, size)
	if err != nil {
		return err
	}
	if bytes.IndexByte(content[:min(len(content), domain.BinarySniffBytes)], 0) >= 0 {
		return nil
	}
	s.q.Lines(content, skip, func(line int, text string) bool {
		s.page.Matches = append(s.page.Matches, domain.RevisionMatch{Path: path, Line: line, Text: text})
		if len(s.page.Matches) < s.n {
			return true
		}
		s.at, err = &domain.RevisionCursor{Path: path, Line: line}, errStopSearch
		return false
	})
	return err
}
