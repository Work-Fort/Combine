package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The CI part of the forge port reads a repository's check results and job
// logs on its upstream forge, re-runs failed jobs, and starts and cancels
// workflow runs. Adapters use the
// repository's upstream token, which never leaves the daemon.

var (
	// ErrForgeNotFound means the forge has no such pull request, commit,
	// check run, job or workflow run, or hides it from the token.
	ErrForgeNotFound = errors.New("not found on the forge")

	// ErrForgeTokenUnavailable means no upstream token could be read for
	// the repository's owner.
	ErrForgeTokenUnavailable = errors.New("upstream token is not readable")

	// ErrForgeCIRunInProgress is returned when re-running the failed jobs
	// of a workflow run that has not finished.
	ErrForgeCIRunInProgress = errors.New("workflow run is still in progress")

	// ErrForgeCIRunFinished is returned when cancelling a workflow run that
	// has already finished.
	ErrForgeCIRunFinished = errors.New("run already finished")

	// ErrForgeCICancelRejected is returned when the forge refuses to cancel a
	// workflow run in its present state, though it has not finished.
	ErrForgeCICancelRejected = errors.New("the forge refused to cancel the run")

	// ErrForgeDispatchRejected is returned when the forge refuses to start a
	// workflow as asked, e.g. for an unknown ref or bad inputs.
	ErrForgeDispatchRejected = errors.New("the forge refused to start the workflow")

	// ErrForgeCIRerunLimit is returned when a head commit's failed jobs were
	// already re-run as often as allowed.
	ErrForgeCIRerunLimit = errors.New("re-run limit reached for this commit")

	// ErrForgeCIRerunConflict is returned when a re-run sequence number is
	// already taken for the commit.
	ErrForgeCIRerunConflict = errors.New("forge CI re-run conflict")
)

// SettingCIMaxReruns is how often the failed jobs of one head commit may be
// re-run through Combine; 0 allows no re-runs.
const SettingCIMaxReruns = "ci_max_reruns"

// Default and highest value of SettingCIMaxReruns.
const (
	DefaultCIMaxReruns = 2
	MaxCIMaxReruns     = 10
)

// ForgePermissionError says which token permission a forge refused the
// request for, e.g. "actions:read". It matches ErrForgeAccessDenied.
type ForgePermissionError struct {
	Permission string
	Message    string
}

func (e *ForgePermissionError) Error() string {
	msg := fmt.Sprintf("the upstream token lacks the %s permission", e.Permission)
	if e.Message != "" {
		msg += " (forge said: " + e.Message + ")"
	}
	return msg
}

// Is makes errors.Is(err, ErrForgeAccessDenied) true.
func (e *ForgePermissionError) Is(target error) bool { return target == ErrForgeAccessDenied }

// ForgeUnavailableError means the forge itself failed (5xx) rather than
// refusing the request. Its message is safe to show to API clients: it never
// holds the forge's response body, a URL or a token.
type ForgeUnavailableError struct {
	// Forge is the forge's display name, e.g. "GitHub".
	Forge string
	// Status is the HTTP status the forge answered.
	Status int
}

// serverErrorText has the usual names of the statuses that mean a server failed.
var serverErrorText = map[int]string{
	500: "Internal Server Error",
	501: "Not Implemented",
	502: "Bad Gateway",
	503: "Service Unavailable",
	504: "Gateway Timeout",
	505: "HTTP Version Not Supported",
	506: "Variant Also Negotiates",
	507: "Insufficient Storage",
	508: "Loop Detected",
	510: "Not Extended",
	511: "Network Authentication Required",
}

func (e *ForgeUnavailableError) Error() string {
	status := strings.TrimSpace(fmt.Sprintf("%d %s", e.Status, serverErrorText[e.Status]))
	return fmt.Sprintf("%s answered %s; try again shortly", e.Forge, status)
}

// Check states, as reported in ForgeCheck.State besides the forge's own
// conclusions (success, failure, neutral, skipped, cancelled, timed_out,
// action_required, stale).
const (
	ForgeCheckPending = "pending"
	ForgeCheckSuccess = "success"
	ForgeCheckFailure = "failure"
)

// ForgeCheck is one check of a commit, e.g. a CI job.
type ForgeCheck struct {
	Name string `json:"name"`
	// State is "pending" until the check completes, then its conclusion.
	State      string `json:"state"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	CheckID    int64  `json:"check_id"`
	// RunID and JobID are set for checks made by the forge's own CI
	// (GitHub Actions); they are what logs and re-runs take.
	RunID       int64      `json:"run_id,omitempty"`
	JobID       int64      `json:"job_id,omitempty"`
	HTMLURL     string     `json:"html_url,omitempty"`
	App         string     `json:"app,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Failed reports whether the check finished unsuccessfully.
func (c ForgeCheck) Failed() bool {
	switch c.State {
	case ForgeCheckFailure, "timed_out", "action_required", "startup_failure":
		return true
	}
	return false
}

// ForgeJobStep is one step of a CI job.
type ForgeJobStep struct {
	Number      int        `json:"number"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Failed reports whether the step failed.
func (s ForgeJobStep) Failed() bool {
	return s.Conclusion == ForgeCheckFailure || s.Conclusion == "timed_out"
}

// ForgeJob is a CI job.
type ForgeJob struct {
	ID          int64          `json:"id"`
	RunID       int64          `json:"run_id"`
	Name        string         `json:"name"`
	Status      string         `json:"status"`
	Conclusion  string         `json:"conclusion,omitempty"`
	HeadSHA     string         `json:"head_sha"`
	HTMLURL     string         `json:"html_url,omitempty"`
	StartedAt   *time.Time     `json:"started_at,omitempty"`
	CompletedAt *time.Time     `json:"completed_at,omitempty"`
	Steps       []ForgeJobStep `json:"steps,omitempty"`
}

// ForgeRun is a CI workflow run.
type ForgeRun struct {
	ID      int64  `json:"id"`
	Name    string `json:"name,omitempty"`
	HeadSHA string `json:"head_sha"`
	// HeadRef is the short name of the branch or tag that the run is for. It is
	// empty if the forge does not say, or if it is in another repository, such as
	// a fork.
	HeadRef    string `json:"head_ref,omitempty"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	Attempt    int    `json:"attempt,omitempty"`
	HTMLURL    string `json:"html_url,omitempty"`
}

// Completed reports whether the run has finished.
func (r ForgeRun) Completed() bool { return r.Status == "completed" }

// ForgeCI is the CI part of the forge port. Adapters that cannot do it return
// an error matching ErrUnsupported. Permission problems are
// *ForgePermissionError, unknown objects ErrForgeNotFound.
type ForgeCI interface {
	// PullRequestHead returns the head commit of a pull request.
	PullRequestHead(ctx context.Context, repo ForgeRepoRef, number int) (string, error)
	// ListChecks returns the latest checks of a commit, sorted by name.
	ListChecks(ctx context.Context, repo ForgeRepoRef, sha string) ([]ForgeCheck, error)
	// GetJob returns a CI job and its steps.
	GetJob(ctx context.Context, repo ForgeRepoRef, jobID int64) (*ForgeJob, error)
	// JobLog returns a job's raw log. Logs longer than maxBytes are cut to
	// their last maxBytes bytes and truncated is true.
	JobLog(ctx context.Context, repo ForgeRepoRef, jobID, maxBytes int64) (log []byte, truncated bool, err error)
	// GetRun returns a workflow run.
	GetRun(ctx context.Context, repo ForgeRepoRef, runID int64) (*ForgeRun, error)
	// IsBranch reports whether name can only mean a branch of the repository: it
	// has such a branch, and no tag with the same name.
	IsBranch(ctx context.Context, repo ForgeRepoRef, name string) (bool, error)
	// RerunFailedJobs re-runs the failed jobs of a finished workflow run.
	RerunFailedJobs(ctx context.Context, repo ForgeRepoRef, runID int64) error
	// CancelRun asks the forge to cancel a workflow run, which stops some time
	// later. force is for runs that do not react to a normal cancel. A finished
	// run is ErrForgeCIRunFinished; other states the forge cannot cancel are
	// ErrForgeCICancelRejected.
	CancelRun(ctx context.Context, repo ForgeRepoRef, runID int64, force bool) error
	// DispatchWorkflow starts a run of a workflow that allows manual starts.
	// The run is nil, without an error, when the forge started it but it
	// could not be told which run it is; callers must not start it again.
	// An unknown workflow, or one without a manual trigger, is
	// ErrForgeNotFound; a bad ref or bad inputs are ErrForgeDispatchRejected.
	DispatchWorkflow(ctx context.Context, repo ForgeRepoRef, d ForgeDispatch) (*ForgeRun, error)
}

// ForgeDispatch asks for a manual workflow run.
type ForgeDispatch struct {
	// Workflow is the workflow's file name, e.g. "check.yml".
	Workflow string
	// Ref is the branch or tag to run on, by its short or full name.
	Ref    string
	Inputs map[string]string
}

// ForgeCIRerun records one re-run of failed jobs requested through Combine.
// Seq numbers the re-runs of a head commit from 1, with gaps where the forge
// refused one.
type ForgeCIRerun struct {
	RepoID    int64
	HeadSHA   string
	Seq       int
	RunID     int64
	ActorID   string
	ActorName string
	CreatedAt time.Time
}

// ForgeCIRerunStore persists re-runs of failed jobs.
type ForgeCIRerunStore interface {
	// CountForgeCIReruns returns how often a head commit was re-run and the
	// highest sequence number in use, 0 if none. Both come from one read, so
	// that a re-run recorded since then conflicts with maxSeq+1.
	CountForgeCIReruns(ctx context.Context, repoID int64, headSHA string) (count, maxSeq int, err error)
	// CreateForgeCIRerun inserts r, returning ErrForgeCIRerunConflict if
	// its sequence number is taken.
	CreateForgeCIRerun(ctx context.Context, r *ForgeCIRerun) error
	// DeleteForgeCIRerun removes a re-run, e.g. when the forge refused it.
	DeleteForgeCIRerun(ctx context.Context, repoID int64, headSHA string, seq int) error
}

// ForgeCIState is the summarized CI state of a commit as last read from the
// upstream forge. An empty State means the commit had no checks.
type ForgeCIState struct {
	Repo      string
	SHA       string
	State     string
	CheckedAt time.Time
}

// ForgeCIStateStore keeps CI states across restarts.
type ForgeCIStateStore interface {
	// PutForgeCIState stores st unless a newer state is stored. It does
	// nothing when the repository does not exist.
	PutForgeCIState(ctx context.Context, st *ForgeCIState) error
	// ListForgeCIStates returns up to limit states, last checked first.
	ListForgeCIStates(ctx context.Context, limit int) ([]*ForgeCIState, error)
	// PruneForgeCIStates deletes the states checked before the cutoff.
	PruneForgeCIStates(ctx context.Context, before time.Time) error
}
