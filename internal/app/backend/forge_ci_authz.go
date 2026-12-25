package backend

import (
	"context"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

const branchRefPrefix = "refs/heads/"

// ErrForgeCIForbidden is returned when the caller may not start, re-run or cancel
// CI for a ref.
var ErrForgeCIForbidden = errors.New("forbidden")

// ForgeCIAuthorizer reports whether the caller may write to a ref, given by its
// full name such as "refs/heads/main". The empty ref stands for everything that
// is not known to be a branch: it needs a right that is not limited to branches.
// A nil ForgeCIAuthorizer allows nothing.
type ForgeCIAuthorizer func(ref string) bool

// outsideBranches reports whether the caller is not limited to branches.
func (a ForgeCIAuthorizer) outsideBranches() bool { return a != nil && a("") }

// branch checks the right to write to a branch, for a caller limited to branches.
// If branch is empty, the error says that what is not covered.
func (a ForgeCIAuthorizer) branch(branch, what string) error {
	const limited = "the rules that give you repo:write are limited to branches"
	if branch == "" {
		return fmt.Errorf("%w: %s and do not cover tags, or %s", ErrForgeCIForbidden, limited, what)
	}
	if a == nil || !a(branchRefPrefix+branch) {
		return fmt.Errorf("%w: %s and cover neither the branch %q nor tags", ErrForgeCIForbidden, limited, branch)
	}
	return nil
}

// authorizeRun checks that the caller may write to the branch that run is for. A
// run for anything else needs a right that is not limited to branches.
func authorizeRun(ctx context.Context, ci domain.ForgeCI, ref domain.ForgeRepoRef, run *domain.ForgeRun, authorize ForgeCIAuthorizer) error {
	if authorize.outsideBranches() {
		return nil
	}
	what := fmt.Sprintf("run %d, which is for a tag, a deleted branch or another repository", run.ID)
	if err := authorize.branch(run.HeadRef, what); err != nil {
		return err
	}
	// The forge names tags and branches alike.
	isBranch, err := ci.IsBranch(ctx, ref, run.HeadRef)
	if err != nil {
		return err
	}
	if !isBranch {
		return authorize.branch("", what)
	}
	return nil
}
