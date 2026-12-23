package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// dispatchLookups and dispatchLookupWait bound the search for a started
	// run that GitHub did not name.
	dispatchLookups    = 5
	dispatchLookupWait = 2 * time.Second
)

// DispatchWorkflow implements domain.ForgeCI. GitHub names the started run
// when asked to (return_run_details); if it answers 204 without one, the run
// is looked up in the workflow's recent runs.
func (f *Forge) DispatchWorkflow(ctx context.Context, repo domain.ForgeRepoRef, d domain.ForgeDispatch) (*domain.ForgeRun, error) {
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	workflow := repoPath(repo) + "/actions/workflows/" + url.PathEscape(d.Workflow)
	body := struct {
		Ref              string            `json:"ref"`
		Inputs           map[string]string `json:"inputs,omitempty"`
		ReturnRunDetails bool              `json:"return_run_details"`
	}{d.Ref, d.Inputs, true}
	var started struct {
		RunID   int64  `json:"workflow_run_id"`
		HTMLURL string `json:"html_url"`
	}
	begin := time.Now()
	resp, err := f.client.Post(ctx, Request{Path: workflow + "/dispatches", Token: token, Body: body}, &started)
	if err != nil {
		return nil, dispatchError(err, repo, d)
	}
	if started.RunID != 0 {
		return &domain.ForgeRun{ID: started.RunID, HTMLURL: started.HTMLURL}, nil
	}
	// By GitHub's clock, whose times are whole seconds.
	since := resp.Date.Add(-time.Since(begin)).Truncate(time.Second).Add(-time.Second)
	return f.findDispatchedRun(ctx, repo, workflow, d.Ref, since), nil
}

// dispatchError maps the errors of starting a workflow. GitHub answers 422
// both for a workflow without the trigger and for a bad ref or inputs.
func dispatchError(err error, repo domain.ForgeRepoRef, d domain.ForgeDispatch) error {
	var status *StatusError
	if errors.As(err, &status) && status.Status == http.StatusUnprocessableEntity {
		if strings.Contains(status.Message, "does not have 'workflow_dispatch' trigger") {
			return fmt.Errorf("%w: workflow %s of %s has no workflow_dispatch trigger on %s", domain.ErrForgeNotFound, d.Workflow, repo, d.Ref)
		}
		return fmt.Errorf("%w: %s", domain.ErrForgeDispatchRejected, status.Message)
	}
	return ciError(err, permActionsWrite, fmt.Sprintf("workflow %s of %s", d.Workflow, repo))
}

// findDispatchedRun returns the one run started by hand on ref since then, or
// nil if there is none yet, several, or the runs cannot be read. The workflow
// was started already, so none of that is an error.
func (f *Forge) findDispatchedRun(ctx context.Context, repo domain.ForgeRepoRef, workflow, ref string, since time.Time) *domain.ForgeRun {
	branch := strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/tags/")
	q := url.Values{
		"event": {"workflow_dispatch"}, "branch": {branch}, "per_page": {strconv.Itoa(forgePerPage)},
		"created": {">=" + since.UTC().Format(time.RFC3339)},
	}
	for attempt := 1; ; attempt++ {
		var list struct {
			WorkflowRuns []ghRun `json:"workflow_runs"`
		}
		_, err := f.get(ctx, repo, workflow+"/runs", q, &list)
		switch {
		case err == nil && len(list.WorkflowRuns) == 1:
			return list.WorkflowRuns[0].domain()
		case err == nil && len(list.WorkflowRuns) > 1, attempt == dispatchLookups:
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(f.dispatchWait):
		}
	}
}
