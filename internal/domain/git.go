package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// RefFormatReftable stores the refs of a repository using reftable.
	RefFormatReftable = "reftable"
	// RefFormatFiles stores the refs of a repository as loose files and packed-refs.
	RefFormatFiles = "files"

	// ZeroOID is the all-zeros Git object ID that stands for no object, e.g. as
	// the old value of a ref that is created.
	ZeroOID = "0000000000000000000000000000000000000000"
)

var (
	// ErrReferenceNotExist is returned when a Git reference does not exist.
	ErrReferenceNotExist = errors.New("reference does not exist")
	// ErrRevisionNotExist is returned when a Git revision is not found.
	ErrRevisionNotExist = errors.New("revision does not exist")
	// ErrRefConflict is returned when a ref is not where a change expects it,
	// because of a concurrent update.
	ErrRefConflict = errors.New("ref update conflict")
	// ErrMergeConflict is returned when two branches change the same thing differently.
	ErrMergeConflict = errors.New("merge conflict")
	// ErrNotBlob is returned when a path names something other than a file.
	ErrNotBlob = errors.New("path is not a file")
)

// HeadMovedError is returned when a branch to merge is not at the expected commit.
type HeadMovedError struct{ Expected, Actual string }

func (e *HeadMovedError) Error() string {
	return fmt.Sprintf("the head is at %s, not at the expected %s", e.Actual, e.Expected)
}

// IsZeroHash reports whether h is the ID that stands for no object, in any
// object format.
func IsZeroHash(h string) bool {
	return len(h) >= len(ZeroOID) && strings.Trim(h, "0") == ""
}

// ValidateRefFormat checks whether format is a supported ref storage.
func ValidateRefFormat(format string) error {
	switch format {
	case RefFormatReftable, RefFormatFiles:
		return nil
	default:
		return fmt.Errorf("unsupported git ref format %q (expected %q or %q)", format, RefFormatReftable, RefFormatFiles)
	}
}

// HookArg is a changed ref, as Git passes it to a server-side hook.
type HookArg struct {
	OldSha  string
	NewSha  string
	RefName string
}

// RefInfo is a branch or tag and the commit it points at.
type RefInfo struct {
	Name string
	SHA  string
}

// CommitInfo describes a commit.
type CommitInfo struct {
	SHA         string    `json:"sha"`
	ShortSHA    string    `json:"short_sha"`
	Message     string    `json:"message"`
	Author      string    `json:"author"`
	AuthorEmail string    `json:"author_email"`
	Date        time.Time `json:"date"`
	Parents     []string  `json:"parents"`
}

// MergeResult contains the result of a merge operation.
type MergeResult struct {
	MergeCommit string
	TreeHash    string
}

// BlobLine is a line of a file.
type BlobLine struct {
	Line    int    `json:"line"`
	Content string `json:"content"`
	// Truncated is true if Content holds only the start of a long line.
	Truncated bool `json:"truncated,omitempty"`
}

// BlobLines is a window of lines of a file.
type BlobLines struct {
	TotalLines int
	IsBinary   bool
	Lines      []BlobLine
}
