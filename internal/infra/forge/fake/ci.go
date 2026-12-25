package fake

import (
	"context"
	"fmt"
	"sync"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ForgeCI = (*Forge)(nil)

// Cancel is a cancelled workflow run.
type Cancel struct {
	RunID int64
	Force bool
}

// ciState is the CI state of a repository.
type ciState struct {
	prs    map[int]string
	checks map[string][]domain.ForgeCheck
	jobs   map[int64]domain.ForgeJob
	logs   map[int64][]byte
	runs   map[int64]domain.ForgeRun
	reruns []int64
	// refs are full names.
	refs map[string]bool
	// deny, when set, is the permission every CI call lacks.
	deny     string
	rerunErr error

	cancels   []Cancel
	cancelErr error

	workflows   map[string]*domain.ForgeRun
	dispatches  []domain.ForgeDispatch
	dispatchErr error
}

func (f *Forge) ci(ctx context.Context, ref domain.ForgeRepoRef) (*ciState, error) {
	st, err := f.enter(ctx, ref, true, "")
	if err != nil {
		return nil, err
	}
	if st.ci == nil {
		st.ci = &ciState{
			prs: map[int]string{}, checks: map[string][]domain.ForgeCheck{}, jobs: map[int64]domain.ForgeJob{},
			logs: map[int64][]byte{}, runs: map[int64]domain.ForgeRun{}, refs: map[string]bool{},
			workflows: map[string]*domain.ForgeRun{},
		}
	}
	if st.ci.deny != "" {
		return nil, &domain.ForgePermissionError{Permission: st.ci.deny}
	}
	return st.ci, nil
}

// editCI changes the CI state of a repository, which must exist.
func (f *Forge) editCI(ref domain.ForgeRepoRef, edit func(*ciState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.repos[ref]
	if st == nil {
		panic("fake forge: unknown repository " + ref.String())
	}
	deny := ""
	if st.ci != nil {
		deny, st.ci.deny = st.ci.deny, ""
	}
	ci, _ := f.ci(context.Background(), ref)
	ci.deny = deny
	edit(ci)
}

// PutPullRequest sets the head commit of a pull request.
func (f *Forge) PutPullRequest(ref domain.ForgeRepoRef, number int, sha string) {
	f.editCI(ref, func(c *ciState) { c.prs[number] = sha })
}

// PutChecks sets the checks of a commit.
func (f *Forge) PutChecks(ref domain.ForgeRepoRef, sha string, checks []domain.ForgeCheck) {
	f.editCI(ref, func(c *ciState) { c.checks[sha] = clone(checks) })
}

// PutJob sets a job and its log.
func (f *Forge) PutJob(ref domain.ForgeRepoRef, job domain.ForgeJob, log []byte) {
	f.editCI(ref, func(c *ciState) { c.jobs[job.ID], c.logs[job.ID] = clone(job), clone(log) })
}

// PutRun sets a workflow run.
func (f *Forge) PutRun(ref domain.ForgeRepoRef, run domain.ForgeRun) {
	f.editCI(ref, func(c *ciState) { c.runs[run.ID] = run })
}

// PutRefs adds branches and tags, by their full names.
func (f *Forge) PutRefs(ref domain.ForgeRepoRef, names ...string) {
	f.editCI(ref, func(c *ciState) {
		for _, name := range names {
			c.refs[name] = true
		}
	})
}

// DenyCI makes every CI call fail for lack of permission; "" allows them.
func (f *Forge) DenyCI(ref domain.ForgeRepoRef, permission string) {
	f.editCI(ref, func(c *ciState) { c.deny = permission })
}

// SetRerunError makes RerunFailedJobs fail with err; nil lets it succeed.
func (f *Forge) SetRerunError(ref domain.ForgeRepoRef, err error) {
	f.editCI(ref, func(c *ciState) { c.rerunErr = err })
}

// Reruns returns the runs whose failed jobs were re-run, in order.
func (f *Forge) Reruns(ref domain.ForgeRepoRef) []int64 {
	var out []int64
	f.editCI(ref, func(c *ciState) { out = clone(c.reruns) })
	return out
}

// SetCancelError makes CancelRun fail with err; nil lets it succeed.
func (f *Forge) SetCancelError(ref domain.ForgeRepoRef, err error) {
	f.editCI(ref, func(c *ciState) { c.cancelErr = err })
}

// Cancels returns the workflow runs that were cancelled, in order.
func (f *Forge) Cancels(ref domain.ForgeRepoRef) []Cancel {
	var out []Cancel
	f.editCI(ref, func(c *ciState) { out = clone(c.cancels) })
	return out
}

// PutWorkflow adds a workflow that can be dispatched, and the run that
// dispatching it reports; nil means the run cannot be identified.
func (f *Forge) PutWorkflow(ref domain.ForgeRepoRef, file string, run *domain.ForgeRun) {
	f.editCI(ref, func(c *ciState) { c.workflows[file] = clone(run) })
}

// SetDispatchError makes DispatchWorkflow fail with err; nil lets it succeed.
func (f *Forge) SetDispatchError(ref domain.ForgeRepoRef, err error) {
	f.editCI(ref, func(c *ciState) { c.dispatchErr = err })
}

// Dispatches returns the workflow runs that were started, in order.
func (f *Forge) Dispatches(ref domain.ForgeRepoRef) []domain.ForgeDispatch {
	var out []domain.ForgeDispatch
	f.editCI(ref, func(c *ciState) { out = clone(c.dispatches) })
	return out
}

// BlockChecks makes ListChecks wait until release is called or its context
// ends, like a forge that does not answer.
func (f *Forge) BlockChecks() (release func()) {
	gate := make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checksGate = gate
	return sync.OnceFunc(func() { close(gate) })
}

// ChecksCalls returns how often ListChecks was called.
func (f *Forge) ChecksCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checksCalls
}

// PullRequestHead implements domain.ForgeCI.
func (f *Forge) PullRequestHead(ctx context.Context, ref domain.ForgeRepoRef, number int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return "", err
	}
	sha, ok := c.prs[number]
	if !ok {
		return "", fmt.Errorf("%w: pull request #%d", domain.ErrForgeNotFound, number)
	}
	return sha, nil
}

// ListChecks implements domain.ForgeCI.
func (f *Forge) ListChecks(ctx context.Context, ref domain.ForgeRepoRef, sha string) ([]domain.ForgeCheck, error) {
	f.mu.Lock()
	f.checksCalls++
	gate := f.checksGate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return nil, err
	}
	checks, ok := c.checks[sha]
	if !ok {
		return nil, fmt.Errorf("%w: commit %s", domain.ErrForgeNotFound, sha)
	}
	return clone(checks), nil
}

// GetJob implements domain.ForgeCI.
func (f *Forge) GetJob(ctx context.Context, ref domain.ForgeRepoRef, jobID int64) (*domain.ForgeJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return nil, err
	}
	job, ok := c.jobs[jobID]
	if !ok {
		return nil, fmt.Errorf("%w: job %d", domain.ErrForgeNotFound, jobID)
	}
	job = clone(job)
	return &job, nil
}

// JobLog implements domain.ForgeCI.
func (f *Forge) JobLog(ctx context.Context, ref domain.ForgeRepoRef, jobID, maxBytes int64) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	log, ok := c.logs[jobID]
	if !ok {
		return nil, false, fmt.Errorf("%w: log of job %d", domain.ErrForgeNotFound, jobID)
	}
	if int64(len(log)) > maxBytes {
		return clone(log[int64(len(log))-maxBytes:]), true, nil
	}
	return clone(log), false, nil
}

// GetRun implements domain.ForgeCI.
func (f *Forge) GetRun(ctx context.Context, ref domain.ForgeRepoRef, runID int64) (*domain.ForgeRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return nil, err
	}
	run, ok := c.runs[runID]
	if !ok {
		return nil, fmt.Errorf("%w: run %d", domain.ErrForgeNotFound, runID)
	}
	return &run, nil
}

// IsBranch implements domain.ForgeCI.
func (f *Forge) IsBranch(ctx context.Context, ref domain.ForgeRepoRef, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return false, err
	}
	return c.refs["refs/heads/"+name] && !c.refs["refs/tags/"+name], nil
}

// RerunFailedJobs implements domain.ForgeCI.
func (f *Forge) RerunFailedJobs(ctx context.Context, ref domain.ForgeRepoRef, runID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return err
	}
	if _, ok := c.runs[runID]; !ok {
		return fmt.Errorf("%w: run %d", domain.ErrForgeNotFound, runID)
	}
	if c.rerunErr != nil {
		return c.rerunErr
	}
	c.reruns = append(c.reruns, runID)
	return nil
}

// CancelRun implements domain.ForgeCI. The run keeps its state, like one that
// has not stopped yet.
func (f *Forge) CancelRun(ctx context.Context, ref domain.ForgeRepoRef, runID int64, force bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return err
	}
	if c.cancelErr != nil {
		return c.cancelErr
	}
	run, ok := c.runs[runID]
	if !ok {
		return fmt.Errorf("%w: run %d", domain.ErrForgeNotFound, runID)
	}
	if run.Completed() {
		return fmt.Errorf("%w: run %d", domain.ErrForgeCIRunFinished, runID)
	}
	c.cancels = append(c.cancels, Cancel{RunID: runID, Force: force})
	return nil
}

// DispatchWorkflow implements domain.ForgeCI.
func (f *Forge) DispatchWorkflow(ctx context.Context, ref domain.ForgeRepoRef, d domain.ForgeDispatch) (*domain.ForgeRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.ci(ctx, ref)
	if err != nil {
		return nil, err
	}
	if c.dispatchErr != nil {
		return nil, c.dispatchErr
	}
	run, ok := c.workflows[d.Workflow]
	if !ok {
		return nil, fmt.Errorf("%w: workflow %s", domain.ErrForgeNotFound, d.Workflow)
	}
	c.dispatches = append(c.dispatches, clone(d))
	return clone(run), nil
}
