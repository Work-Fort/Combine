package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

var upstreamUnpublishTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "combine",
	Subsystem: "upstream",
	Name:      "unpublish_total",
	Help:      "Total deletions of published feature branches on the upstream by result",
}, []string{"result"})

// UnpublishBranchOptions configures deleting one published branch on the upstream.
type UnpublishBranchOptions struct {
	UpstreamBranch string `json:"upstream_branch"`
	// ExpectedSHA is the full commit SHA the upstream branch must still be at.
	// It is required: nil or anything but a full SHA is refused.
	ExpectedSHA *string `json:"expected_sha,omitempty"`
	DryRun      bool    `json:"dry_run,omitempty"`

	Caller *domain.Identity `json:"-"`
}

// UnpublishResult reports the outcome of deleting a branch on the upstream.
type UnpublishResult struct {
	Repo           string `json:"repo"`
	UpstreamBranch string `json:"upstream_branch"`
	UpstreamURL    string `json:"upstream_url"`
	// Commit is the commit the branch was at, so it can be restored.
	Commit  string `json:"commit,omitempty"`
	DryRun  bool   `json:"dry_run"`
	Deleted bool   `json:"deleted"`
	// AlreadyGone means the upstream has no such branch; nothing was changed.
	AlreadyGone bool `json:"already_gone,omitempty"`
}

// sha1Len and sha256Len are the lengths of full hex commit SHAs.
const (
	sha1Len   = 40
	sha256Len = 64
)

// UnpublishBranch deletes one branch on the repository's upstream, provided it
// is still at opts.ExpectedSHA. It never touches any branch in Combine. Trunk
// (the default branch in Combine or on the upstream, anything matching
// upstream_public_branches, and main or master) is always refused, whatever
// the repository settings and the caller's role. Tags cannot be named.
func (d *Backend) UnpublishBranch(ctx context.Context, name string, opts UnpublishBranchOptions) (*UnpublishResult, error) {
	res, err := d.unpublishBranch(ctx, name, opts)
	switch {
	case err == nil && res.DryRun:
		upstreamUnpublishTotal.WithLabelValues("dry_run").Inc()
	case err == nil && res.AlreadyGone:
		upstreamUnpublishTotal.WithLabelValues("already_gone").Inc()
	case err == nil:
		upstreamUnpublishTotal.WithLabelValues("success").Inc()
	case errors.Is(err, ErrTrunkProtected), errors.Is(err, domain.ErrMergeCeiling):
		upstreamUnpublishTotal.WithLabelValues("denied").Inc()
	default:
		upstreamUnpublishTotal.WithLabelValues("error").Inc()
	}
	return res, err
}

func (d *Backend) unpublishBranch(ctx context.Context, name string, opts UnpublishBranchOptions) (*UnpublishResult, error) {
	name = utils.SanitizeRepo(name)
	target := strings.TrimSpace(opts.UpstreamBranch)
	if strings.HasPrefix(target, "refs/") && !strings.HasPrefix(target, "refs/heads/") {
		return nil, fmt.Errorf("%w: only branches can be unpublished, not %q", ErrUpstreamValidation, target)
	}
	target = strings.TrimPrefix(target, "refs/heads/")
	if err := ValidateBranchName(target); err != nil {
		return nil, err
	}
	if opts.ExpectedSHA == nil {
		return nil, fmt.Errorf("%w: expected_sha is required: the full commit SHA the upstream branch is expected to be at", ErrUpstreamValidation)
	}
	expected := *opts.ExpectedSHA
	if !isFullSHA(expected, sha1Len) && !isFullSHA(expected, sha256Len) {
		return nil, fmt.Errorf("%w: expected_sha must be the full lowercase commit SHA the upstream branch is expected to be at, got %q", ErrUpstreamValidation, expected)
	}
	if target == "main" || target == "master" {
		return nil, unpublishTrunkError(target)
	}

	mu := d.repoSyncLock(name)
	mu.Lock()
	defer mu.Unlock()

	repo, err := d.store.GetRepoByName(ctx, name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrRepoNotFound
		}
		return nil, err
	}
	if repo.UpstreamURL == "" {
		return nil, fmt.Errorf("%w: repository %q has no upstream_url configured", ErrUpstreamValidation, name)
	}
	// Main branches are refused below, for everyone.
	if err := d.checkMergeCeiling(ctx, name, branchWrite{change: domain.BranchPublish, branch: target}, CallerIsPerson(ctx)); err != nil {
		return nil, err
	}
	r, err := d.OpenRepo(name)
	if err != nil {
		return nil, err
	}
	if matchesAnyGlob(repo.UpstreamPublicBranches, target) || (r.DefaultBranch() != "" && r.DefaultBranch() == target) {
		return nil, unpublishTrunkError(target)
	}

	conn, err := d.connectUpstream(ctx, repo.UpstreamURL)
	if err != nil {
		return nil, err
	}
	env, err := d.upstreamGitEnv(ctx, os.Environ(), repo.UpstreamURL, conn)
	if err != nil {
		return nil, err
	}
	upstreamDefault, current, err := lsRemoteHeadAndBranch(ctx, r.Path, repo.UpstreamURL, target, env, conn.net)
	if err != nil {
		return nil, err
	}
	// The upstream's default branch can differ from Combine's. If it is
	// unknown, any branch could be it.
	if upstreamDefault == "" || upstreamDefault == target {
		return nil, unpublishTrunkError(target)
	}

	res := &UnpublishResult{
		Repo:           name,
		UpstreamBranch: target,
		UpstreamURL:    repo.UpstreamURL,
		DryRun:         opts.DryRun,
	}
	if current == "" {
		res.AlreadyGone = true
		return res, nil
	}
	if current != expected {
		return nil, fmt.Errorf("%w: stale expected_sha: upstream branch %q is at %s, not the expected %s", ErrUpstreamConflict, target, current, expected)
	}
	res.Commit = current
	if opts.DryRun {
		return res, nil
	}

	finishAudit, err := d.startForceAudit(ctx, &domain.ForcePublish{
		ID:             uuid.NewString(),
		Repo:           name,
		UpstreamURL:    repo.UpstreamURL,
		UpstreamBranch: target,
		OldSHA:         current,
		Result:         domain.ForcePublishPending,
		StartedAt:      time.Now(),
	}, opts.Caller, "unpublish")
	if err != nil {
		return nil, err
	}

	// Delete exactly this one branch, only if it is still at the expected
	// commit. A URL, not a named remote, so no local ref is updated.
	cmd := exec.CommandContext(ctx, "git", "push",
		fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", target, expected),
		repo.UpstreamURL, ":refs/heads/"+target)
	cmd.Dir = r.Path
	cmd.Env = env
	if out, pushErr := cmd.CombinedOutput(); pushErr != nil {
		outStr := conn.net.Redact(strings.TrimSpace(string(out)))
		if strings.Contains(strings.ToLower(outStr), "rejected") {
			finishAudit(domain.ForcePublishRejected)
			return nil, fmt.Errorf("%w: %s", ErrUpstreamConflict, outStr)
		}
		finishAudit(domain.ForcePublishError)
		return nil, fmt.Errorf("git push upstream: %w: %s", pushErr, outStr)
	}
	finishAudit(domain.ForcePublishDeleted)
	res.Deleted = true
	return res, nil
}

func unpublishTrunkError(target string) error {
	return fmt.Errorf("%w: cannot unpublish trunk branch %q; the default branch, upstream_public_branches, main and master are never deleted", ErrTrunkProtected, target)
}
