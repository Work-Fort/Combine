package domain

import (
	"context"
	"strings"
	"time"
)

// RepoContribution connects a repository here with two on a forge: the upstream, where
// pull requests are opened and events and commits come from, and a fork of it, where
// branches are published. Only IDs identify them; the names are for people.
type RepoContribution struct {
	RepoID   int64
	Provider string
	// UpstreamRepoID and ForkRepoID never change.
	UpstreamRepoID, ForkRepoID string
	// UpstreamBaseRef is the branch that pull requests go into.
	UpstreamBaseRef string

	UpstreamName, ForkName             string // OWNER/REPO as they are now
	UpstreamVisibility, ForkVisibility ForgeVisibility
	// ForkVerified is whether the forge said at the last look that the one is a fork
	// of the other, and that nothing the person confirmed has changed.
	ForkVerified bool
	// AccountID and AccountLogin are the account on the forge that publishes.
	AccountID, AccountLogin string
	Revision                int64
}

// ContributionPR is a pull request upstream that Combine opened for a repository. No
// other pull request of a busy upstream is of interest.
type ContributionPR struct {
	RepoID int64
	// Number is the one upstream.
	Number int64
	// HeadBranch is the branch in the fork, and BaseRef the one upstream.
	HeadBranch, HeadSHA, BaseRef string
	// Open is whether it is still followed.
	Open bool
	// CheckedAt is when the forge was last asked. Validator belongs to that answer.
	CheckedAt time.Time
	Validator ForgeValidator
}

// ContributionStore persists contributions. Both go away with their repository.
type ContributionStore interface {
	// GetContribution returns ErrNotFound for a repository that isn't connected
	// through a fork.
	GetContribution(ctx context.Context, repoID int64) (*RepoContribution, error)
	// SaveContribution creates or replaces the contribution of a repository.
	SaveContribution(ctx context.Context, c *RepoContribution) error
	// TrackContributionPR starts to follow a pull request. It changes nothing if that
	// is known already.
	TrackContributionPR(ctx context.Context, pr *ContributionPR) error
	// SaveContributionPR writes what can change of a pull request that is followed.
	SaveContributionPR(ctx context.Context, pr *ContributionPR) error
	// ListContributionPRs returns the open ones, the longest unchecked first.
	ListContributionPRs(ctx context.Context, repoID int64) ([]*ContributionPR, error)
}

// SameForgeOwner reports whether two OWNER/REPO names have the same owner.
func SameForgeOwner(a, b string) bool {
	x, _, _ := strings.Cut(a, "/")
	y, _, _ := strings.Cut(b, "/")
	return x != "" && strings.EqualFold(x, y)
}
