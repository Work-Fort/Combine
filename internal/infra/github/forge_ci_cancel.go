package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// CancelRun implements domain.ForgeCI.
func (f *Forge) CancelRun(ctx context.Context, repo domain.ForgeRepoRef, runID int64, force bool) error {
	token, err := f.token(ctx, repo)
	if err != nil {
		return err
	}
	action := "/cancel"
	if force {
		action = "/force-cancel"
	}
	path := repoPath(repo) + "/actions/runs/" + strconv.FormatInt(runID, 10) + action
	if _, err := f.client.Post(ctx, Request{Path: path, Token: token}, nil); err != nil {
		var status *StatusError
		if errors.As(err, &status) && status.Status == http.StatusConflict {
			// Mostly "Cannot cancel a workflow run that is completed.", but
			// also e.g. for a re-run that is not queued yet.
			if strings.Contains(strings.ToLower(status.Message), "completed") {
				return fmt.Errorf("%w: run %d of %s", domain.ErrForgeCIRunFinished, runID, repo)
			}
			return fmt.Errorf("%w: %s", domain.ErrForgeCICancelRejected, status.Message)
		}
		return ciError(err, permActionsWrite, fmt.Sprintf("workflow run %d of %s", runID, repo))
	}
	return nil
}
