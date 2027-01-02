package domain

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

// Reading one exact revision: the directories and files of one commit, as bytes, and a search
// in them. The rules are in workfort/combine/v1/revision_read.proto.

// The refusals of a revision read, besides ErrRepoNotFound, ErrRevisionNotExist,
// ErrFileNotFound and ErrNotBlob.
var (
	// ErrRevisionRequest means that a value is missing or breaks a rule.
	ErrRevisionRequest = errors.New("invalid revision request")
	// ErrRevisionForbidden means that the caller may see the repository, but not read it.
	ErrRevisionForbidden = errors.New("the repository may not be read")
	// ErrNotDirectory means that a path to list is something else.
	ErrNotDirectory = errors.New("path is not a directory")
	// ErrRevisionLimit means that a call needs more work than RevisionLimits allows.
	ErrRevisionLimit = errors.New("over a limit on work")
)

const (
	// MaxRevisionPath bounds a path, in bytes.
	MaxRevisionPath = 4096
	// BinarySniffBytes is how much of a file is checked for NUL bytes, like Git.
	BinarySniffBytes = 8000

	defaultRevisionPage   = 200
	maxRevisionPage       = 500
	defaultRevisionWindow = 64 << 10
	maxRevisionWindow     = 256 << 10
)

// RevisionLimits bound the work of one call. Both also count what is skipped.
type RevisionLimits struct {
	// Entries are the tree entries read: on the way to a path, and in the directory. For a
	// search, they are those of all directories.
	Entries int
	// Bytes are those of a file from its start to the end of the window, or of all files
	// that a search reads.
	Bytes int64
	// Download is the size of the largest file that is sent as a whole.
	Download int64
	// SearchFile is the size of the largest file that is searched.
	SearchFile int64
	// SearchFiles is how many files a search looks at.
	SearchFiles int
	// SearchTime is when a search ends with what it has. It always gets some way, so that
	// the next page can go on.
	SearchTime time.Duration
}

// DefaultRevisionLimits are those of the contract. It has none for downloads: theirs is the
// size up to which Git may store a file as a difference, and then loads it as a whole. Those
// of a search are Combine's own.
func DefaultRevisionLimits() RevisionLimits {
	return RevisionLimits{
		Entries: 100000, Bytes: 16 << 20, Download: 512 << 20,
		SearchFile: 1 << 20, SearchFiles: 10000, SearchTime: 10 * time.Second,
	}
}

// RevisionPageSize returns how many entries or matches a page has if limit was asked for.
func RevisionPageSize(limit int) int {
	if limit == 0 {
		return defaultRevisionPage
	}
	return min(limit, maxRevisionPage)
}

// Window returns how many bytes to read at offset from a file of size bytes. It decides
// from the numbers, before anything of the file is read. maxBytes may be 0.
func (l RevisionLimits) Window(size, offset int64, maxBytes int) (int64, error) {
	if offset < 0 || maxBytes < 0 || offset > size {
		return 0, ErrRevisionRequest
	}
	if maxBytes == 0 {
		maxBytes = defaultRevisionWindow
	}
	n := min(int64(maxBytes), maxRevisionWindow, size-offset)
	// The end of the file needs no content.
	if n > 0 && n > l.Bytes-offset {
		return 0, ErrRevisionLimit
	}
	return n, nil
}

// ValidCommitID reports whether s is a full SHA-1 ID as Git writes it.
func ValidCommitID(s string) bool {
	return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
}

// ValidRevisionPath reports whether path can name something in a tree. The top directory,
// which is empty, isn't included. Names are literal: a backslash, a newline and bytes that
// aren't UTF-8 are normal parts of them.
func ValidRevisionPath(path []byte) bool {
	if len(path) == 0 || len(path) > MaxRevisionPath || bytes.IndexByte(path, 0) >= 0 {
		return false
	}
	for name := range bytes.SplitSeq(path, []byte("/")) {
		if s := string(name); s == "" || s == "." || s == ".." {
			return false
		}
	}
	return true
}

// invalidRefName matches what git check-ref-format refuses, and names that start with a
// dash.
var invalidRefName = regexp.MustCompile("^[-/.]|[/.]$|//|/\\.|\\.\\.|@\\{|^@$|[\\x00-\\x20\\x7f~^:?*\\[\\\\]|\\.lock(/|$)")

// RevisionRefs returns the full names of the refs that ref can mean, the first one that
// exists counts. There are none if ref names something that Combine doesn't serve to
// readers. It returns ErrRevisionRequest if Git doesn't allow the name.
//
// Only branches and tags are served. Everything else is Combine's own, such as the state
// of an upstream.
func RevisionRefs(ref string) ([]string, error) {
	switch {
	case ref == "" || invalidRefName.MatchString(ref):
		return nil, ErrRevisionRequest
	case strings.HasPrefix(ref, "refs/heads/"), strings.HasPrefix(ref, "refs/tags/"):
		return []string{ref}, nil
	case strings.HasPrefix(ref, "refs/"):
		return nil, nil
	}
	return []string{"refs/heads/" + ref, "refs/tags/" + ref}, nil
}

// Revision is one commit.
type Revision struct {
	// Ref is the full name of the ref that was resolved, or "" for a commit ID.
	Ref          string
	Commit, Tree string
}

// RevisionTreeEntry is an entry of a directory. Its strings are the bytes that Git has.
type RevisionTreeEntry struct {
	Name string
	Mode GitFileMode
	ID   string
	// Size is only set for files and symbolic links.
	Size int64
}

// RevisionTreePage is a part of a directory, in the order of the Git tree.
type RevisionTreePage struct {
	// Tree is the top tree of the commit.
	Tree    string
	Entries []RevisionTreeEntry
	// More is whether another page follows.
	More bool
	// Truncated is set on the last page if the limit left out entries.
	Truncated bool
}

// RevisionFileWindow is a part of a file.
type RevisionFileWindow struct {
	ID      string
	Size    int64
	Content []byte
	// Binary is about the start of the file, so it is the same for every window.
	Binary bool
}

// RevisionFile is a whole file while it is read.
type RevisionFile struct {
	ID   string
	Size int64
	// Content has Size bytes, or fewer if reading fails.
	Content io.Reader
}

// RevisionReader is the port for reading commits of the hosted repositories by ID. repo is
// a name in GitRepositories. It knows nothing of callers: whoever uses it checks their
// access before each call.
type RevisionReader interface {
	// ResolveRef returns the revision that a ref of RevisionRefs points to, or of the
	// default branch if ref is empty. It returns ErrRevisionNotExist if there is none, and
	// ErrRevisionRequest for an invalid name.
	ResolveRef(ctx context.Context, repo, ref string) (Revision, error)
	// Revision returns the revision with a commit ID, reachable or not, or
	// ErrRevisionNotExist if the ID isn't one of a commit.
	Revision(ctx context.Context, repo, commit string) (Revision, error)
	// CheckReachable returns ErrRevisionNotExist unless a branch or tag reaches commit now.
	// For the ID of an annotated tag it answers about the tag's commit; the other methods
	// refuse such an ID.
	CheckReachable(ctx context.Context, repo, commit string) error
	// ReadTree returns up to n entries of a directory, after the first skip. dir is empty
	// for the top one.
	ReadTree(ctx context.Context, repo, commit, dir string, skip, n int, lim RevisionLimits) (*RevisionTreePage, error)
	// ReadFile returns the window of a regular file that RevisionLimits.Window allows.
	ReadFile(ctx context.Context, repo, commit, path string, offset int64, maxBytes int, lim RevisionLimits) (*RevisionFileWindow, error)
	// StreamFile calls send once with a regular file of up to RevisionLimits.Download
	// bytes, which can only be read until send returns. It returns the error of send.
	StreamFile(ctx context.Context, repo, commit, path string, lim RevisionLimits, send func(RevisionFile) error) error
	// Search returns up to n matches after a cursor, in regular files that aren't binary. A
	// limit ends the page early instead of failing. It returns ErrRevisionRequest if the
	// commit doesn't have the place of the cursor.
	Search(ctx context.Context, repo, commit string, q RevisionSearch, after RevisionCursor, n int, lim RevisionLimits) (*RevisionSearchPage, error)
}
