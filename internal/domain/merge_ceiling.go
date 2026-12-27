package domain

import (
	"errors"
	"time"
)

// MergeCeiling says who may merge into the main branch of a repository, with the
// numbers of workfort.common.v1.MergePolicy. It is a ceiling and gives no rights:
// nothing passes it, neither pr:merge nor repo:admin nor a super admin.
//
// It is called a ceiling here because "merge policy" already means the merge
// methods that a repository allows.
//
// A value that is not one of these constants means that nobody may merge.
type MergeCeiling int32

const (
	// MergeCeilingUnset leaves it to the usual rights.
	MergeCeilingUnset MergeCeiling = 0
	// MergeCeilingLead also leaves it to the usual rights in Combine. Flow checks
	// reviews and checks.
	MergeCeilingLead MergeCeiling = 1
	// MergeCeilingHuman lets only a person change the main branch.
	MergeCeilingHuman MergeCeiling = 2
	// MergeCeilingUpstream refuses every merge, every push to the main branch and
	// every push to the upstream.
	MergeCeilingUpstream MergeCeiling = 3
)

// Known reports whether c is a ceiling that can be set.
func (c MergeCeiling) Known() bool { return c >= MergeCeilingLead && c <= MergeCeilingUpstream }

// ErrMergeCeilingStale is returned when the ceiling is set with another revision
// than the current one.
var ErrMergeCeilingStale = errors.New("the merge policy has another revision")

// ErrMergeCeiling is returned for a change that the merge ceiling of a repository
// doesn't allow, whatever the rights of the caller.
var ErrMergeCeiling = errors.New("merge policy")

// MergeCeilingError is an ErrMergeCeiling with the reason to show.
type MergeCeilingError struct{ Reason string }

func (e *MergeCeilingError) Error() string { return e.Reason }

func (e *MergeCeilingError) Unwrap() error { return ErrMergeCeiling }

// BranchChange is a way to change a branch.
type BranchChange int

const (
	// BranchMerge merges a pull request, here or on the upstream.
	BranchMerge BranchChange = iota
	// BranchPush pushes to a branch in Combine, or deletes one.
	BranchPush
	// BranchPublish pushes to a branch of the upstream, or deletes one.
	BranchPublish
)

// Check returns a MergeCeilingError if c refuses change. person says whether the
// credential of the caller proves that a person is calling. isMain says whether
// the change is to the main branch; it is only called when that decides.
func (c MergeCeiling) Check(change BranchChange, person bool, isMain func() bool) error {
	var reason string
	switch c {
	case MergeCeilingUnset, MergeCeilingLead:
		return nil
	case MergeCeilingHuman:
		if person || !isMain() {
			return nil
		}
		if change == BranchMerge {
			return &MergeCeilingError{Reason: "Only a person may merge here."}
		}
		return &MergeCeilingError{Reason: "Only a person may change the main branch here, signed in directly: API keys, SSH keys and certificates don't prove who is calling."}
	case MergeCeilingUpstream:
		reason = "The upstream maintainers decide."
	default:
		reason = "Nobody may merge here: this version of Combine doesn't know the merge policy of the repository."
	}
	if change == BranchPush && !isMain() {
		return nil
	}
	return &MergeCeilingError{Reason: reason}
}

// MergeCeilingChange sets the merge ceiling of a repository.
type MergeCeilingChange struct {
	RepoID  int64
	Ceiling MergeCeiling
	// ExpectedRevision must be the current revision, 0 if none was ever set.
	ExpectedRevision int64
	At               time.Time
}
