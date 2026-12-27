package backend

import (
	"context"
	"fmt"
)

// ForgeCancelRequest asks to cancel a workflow run. The actor is for the audit
// trail.
type ForgeCancelRequest struct {
	// Force skips the steps and jobs that would still run after a normal
	// cancel, for runs that do not react to one.
	Force     bool
	Authorize ForgeCIAuthorizer
	ActorID   string
	ActorName string
}

// ForgeCancelResult reports a run whose cancellation the forge accepted. The
// run stops some time after that.
type ForgeCancelResult struct {
	Repo  string `json:"repo"`
	RunID int64  `json:"run_id"`
	Force bool   `json:"force"`
}

// CancelForgeRun cancels a workflow run on the repository's upstream forge.
func (d *Backend) CancelForgeRun(ctx context.Context, name string, runID int64, req ForgeCancelRequest) (*ForgeCancelResult, error) {
	if runID <= 0 {
		return nil, fmt.Errorf("%w: invalid run id %d", ErrInvalidCIRequest, runID)
	}
	repo, ref, err := d.forgeRepo(ctx, name)
	if err != nil {
		return nil, err
	}
	ci, err := d.forgeCI(ref)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	if !req.Authorize.outsideBranches() {
		run, err := ci.GetRun(ctx, ref, runID)
		if err != nil {
			return nil, err
		}
		if err := authorizeRun(ctx, ci, ref, run, req.Authorize); err != nil {
			return nil, err
		}
	}

	logger := d.logger.With("audit", "forge_run_cancel", "actor", req.ActorName, "actor_id", req.ActorID,
		"repo", repo.Name, "upstream", ref.String(), "run_id", runID, "force", req.Force)
	if err := ci.CancelRun(ctx, ref, runID, req.Force); err != nil {
		logger.Warn("failed to cancel a workflow run on the forge", "err", err)
		return nil, err
	}
	logger.Info("cancelled a workflow run on the forge")
	return &ForgeCancelResult{Repo: repo.Name, RunID: runID, Force: req.Force}, nil
}
