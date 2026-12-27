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
	// MergeCeilingLead lets only a person or a Lead of the repository's project
	// change the main branch. Flow checks reviews and checks.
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
type MergeCeilingError struct {
	Reason string
	// Cause is ErrNotProjectLead if a Lead could have made the change.
	Cause error
}

func (e *MergeCeilingError) Error() string { return e.Reason }

func (e *MergeCeilingError) Unwrap() []error {
	if e.Cause == nil {
		return []error{ErrMergeCeiling}
	}
	return []error{ErrMergeCeiling, e.Cause}
}

// CeilingCaller is what the credential of a caller proves to a merge ceiling: a
// person, an agent, or nothing (the zero value). Nobody is both.
type CeilingCaller struct {
	Person bool
	// AgentID is the ID in Hive of a verified agent.
	AgentID string
}

// Principal returns the agent as a principal, or the zero value.
func (c CeilingCaller) Principal() Principal {
	if c.Person || c.AgentID == "" {
		return Principal{}
	}
	return Principal{Kind: PrincipalAgent, ID: c.AgentID}
}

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
// the change is to the main branch, and lead is CheckProjectLead for the caller
// and the project of the repository. Both are only called when they decide. If
// lead can't tell, Check returns its ErrProjectLeadsUnavailable.
func (c MergeCeiling) Check(change BranchChange, person bool, isMain func() bool, lead func() error) error {
	var reason string
	switch c {
	case MergeCeilingUnset:
		return nil
	case MergeCeilingLead:
		if person || !isMain() {
			return nil
		}
		err := lead()
		if !errors.Is(err, ErrNotProjectLead) {
			return err
		}
		return &MergeCeilingError{Reason: "Only a person or a Lead of the repository's project may change the main branch here.", Cause: ErrNotProjectLead}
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
