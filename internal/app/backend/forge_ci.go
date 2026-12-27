package backend

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/Work-Fort/Combine/internal/app/cilog"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// forgeLogDownloadMax caps the log downloaded to cut it down; longer
	// logs keep their end, where failures are.
	forgeLogDownloadMax = 32 << 20
	// ForgeFullLogMax caps a whole job log.
	ForgeFullLogMax = 5 << 20
	// forgeRerunAttempts bounds retries when concurrent re-runs race for a
	// sequence number.
	forgeRerunAttempts = 3
)

// ErrInvalidCIRequest is returned for malformed CI requests.
var ErrInvalidCIRequest = errors.New("invalid CI request")

var commitSHA = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// ForgeCheckSummary counts a commit's checks by outcome.
type ForgeCheckSummary struct {
	Total   int `json:"total"`
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Pending int `json:"pending"`
	// Other counts neutral, skipped and cancelled checks.
	Other int `json:"other"`
}

// ForgeChecksResult lists the checks of a commit on the upstream forge.
type ForgeChecksResult struct {
	Repo     string              `json:"repo"`
	Upstream string              `json:"upstream"`
	SHA      string              `json:"sha"`
	PR       int                 `json:"pr,omitempty"`
	Summary  ForgeCheckSummary   `json:"summary"`
	Checks   []domain.ForgeCheck `json:"checks"`
}

// ForgeJobLog is a CI job's log, cut to its failures unless Full.
type ForgeJobLog struct {
	Repo  string                `json:"repo"`
	Job   domain.ForgeJob       `json:"job"`
	Steps []domain.ForgeJobStep `json:"steps"`
	Full  bool                  `json:"full"`
	// Log is the cut log, or the whole raw log when Full.
	Log string `json:"log"`
	// Excerpt is at most 40 lines that best explain the failure.
	Excerpt []string `json:"excerpt"`
	// Truncated is true when Log is not all of what it should hold.
	Truncated bool `json:"truncated"`
}

// ForgeRerunRequest asks to re-run failed jobs. The actor is for the audit trail.
type ForgeRerunRequest struct {
	Authorize ForgeCIAuthorizer
	ActorID   string
	ActorName string
}

// ForgeRerunResult reports a re-run of failed jobs.
type ForgeRerunResult struct {
	Repo    string `json:"repo"`
	RunID   int64  `json:"run_id"`
	HeadSHA string `json:"head_sha"`
	// Reruns counts the re-runs of the head commit, this one included.
	Reruns    int `json:"reruns"`
	MaxReruns int `json:"max_reruns"`
}

// ForgeRerunLimitError is returned when a commit's failed jobs were re-run
// as often as the ci_max_reruns setting allows. It matches
// domain.ErrForgeCIRerunLimit.
type ForgeRerunLimitError struct {
	HeadSHA string
	Count   int
	Max     int
}

func (e *ForgeRerunLimitError) Error() string {
	return fmt.Sprintf("%s: commit %s was re-run %d of %d times", domain.ErrForgeCIRerunLimit, e.HeadSHA, e.Count, e.Max)
}

// Is makes errors.Is(err, domain.ErrForgeCIRerunLimit) true.
func (e *ForgeRerunLimitError) Is(target error) bool { return target == domain.ErrForgeCIRerunLimit }

// forgeCI returns the CI part of the forge adapter.
func (d *Backend) forgeCI(ref domain.ForgeRepoRef) (domain.ForgeCI, error) {
	f, err := d.forge(ref)
	if err != nil {
		return nil, err
	}
	ci, ok := f.(domain.ForgeCI)
	if !ok {
		return nil, domain.Unsupported(f.Kind(), "CI checks")
	}
	return ci, nil
}

// ForgeChecks lists the latest checks of a commit, or of a pull request's
// head commit when pr is set, on the repository's upstream forge.
func (d *Backend) ForgeChecks(ctx context.Context, name, sha string, pr int) (*ForgeChecksResult, error) {
	if (sha == "") == (pr == 0) {
		return nil, fmt.Errorf("%w: give either a commit sha or a pull request number", ErrInvalidCIRequest)
	}
	if sha != "" && !commitSHA.MatchString(sha) {
		return nil, fmt.Errorf("%w: %q is not a commit sha", ErrInvalidCIRequest, sha)
	}
	if pr < 0 {
		return nil, fmt.Errorf("%w: invalid pull request number %d", ErrInvalidCIRequest, pr)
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
	if pr > 0 {
		if sha, err = ci.PullRequestHead(ctx, ref, pr); err != nil {
			return nil, err
		}
	}
	asked := d.ciStates.time()
	checks, err := ci.ListChecks(ctx, ref, sha)
	if err != nil {
		return nil, err
	}
	if checks == nil {
		checks = []domain.ForgeCheck{}
	}
	res := &ForgeChecksResult{Repo: repo.Name, Upstream: ref.String(), SHA: sha, PR: pr, Checks: checks}
	summarizeChecks(res)
	d.rememberForgeChecks(repo.Name, res, asked)
	return res, nil
}

// summarizeChecks counts the checks of res by outcome.
func summarizeChecks(res *ForgeChecksResult) {
	for _, c := range res.Checks {
		res.Summary.Total++
		switch {
		case c.State == domain.ForgeCheckPending:
			res.Summary.Pending++
		case c.State == domain.ForgeCheckSuccess:
			res.Summary.Passed++
		case c.Failed():
			res.Summary.Failed++
		default:
			res.Summary.Other++
		}
	}
}

// ForgeJobLog returns a CI job's log. By default it holds the failed steps'
// lines around the failing lines, without ANSI codes and timestamps, capped
// at 64 KiB; full returns the whole raw log, keeping its last 5 MiB.
func (d *Backend) ForgeJobLog(ctx context.Context, name string, jobID int64, full bool) (*ForgeJobLog, error) {
	if jobID <= 0 {
		return nil, fmt.Errorf("%w: invalid job id %d", ErrInvalidCIRequest, jobID)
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
	job, err := ci.GetJob(ctx, ref, jobID)
	if err != nil {
		return nil, err
	}
	limit := int64(forgeLogDownloadMax)
	if full {
		limit = ForgeFullLogMax
	}
	raw, cut, err := ci.JobLog(ctx, ref, jobID, limit)
	if err != nil {
		return nil, err
	}
	res := &ForgeJobLog{Repo: repo.Name, Job: *job, Steps: job.Steps, Full: full}
	res.Job.Steps = nil
	if res.Steps == nil {
		res.Steps = []domain.ForgeJobStep{}
	}
	lines := cilog.FailedStepLines(cilog.Parse(raw), job.Steps)
	res.Excerpt = cilog.Excerpt(lines)
	if full {
		res.Log, res.Truncated = string(raw), cut
		return res, nil
	}
	c := cilog.Cut(lines)
	res.Log, res.Truncated = c.Text, c.Truncated || cut
	return res, nil
}

// ciMaxReruns returns how often a head commit's failed jobs may be re-run.
func (d *Backend) ciMaxReruns(ctx context.Context) (int, error) {
	v, err := d.Settings().Usable(ctx, domain.SettingCIMaxReruns)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("setting %s: %w", domain.SettingCIMaxReruns, err)
	}
	return n, nil
}

// RerunForgeFailedJobs re-runs the failed jobs of a finished workflow run, at
// most as often per head commit as the ci_max_reruns setting allows. Each re-run
// is recorded with who asked for it.
func (d *Backend) RerunForgeFailedJobs(ctx context.Context, name string, runID int64, req ForgeRerunRequest) (*ForgeRerunResult, error) {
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
	run, err := ci.GetRun(ctx, ref, runID)
	if err != nil {
		return nil, err
	}
	if err := authorizeRun(ctx, ci, ref, run, req.Authorize); err != nil {
		return nil, err
	}
	if !run.Completed() {
		return nil, fmt.Errorf("%w: run %d is %s", domain.ErrForgeCIRunInProgress, runID, run.Status)
	}
	if run.HeadSHA == "" {
		return nil, fmt.Errorf("forge reported no head commit for run %d", runID)
	}

	maxReruns, err := d.ciMaxReruns(ctx)
	if err != nil {
		return nil, err
	}
	rec := &domain.ForgeCIRerun{RepoID: repo.ID, HeadSHA: run.HeadSHA, RunID: runID, ActorID: req.ActorID, ActorName: req.ActorName}
	var reruns int // of the head commit, this one included
	for attempt := 1; ; attempt++ {
		n, maxSeq, err := d.store.CountForgeCIReruns(ctx, repo.ID, run.HeadSHA)
		if err != nil {
			return nil, err
		}
		if n >= maxReruns {
			return nil, &ForgeRerunLimitError{HeadSHA: run.HeadSHA, Count: n, Max: maxReruns}
		}
		// A refused re-run leaves a gap, so the count may lag behind the
		// highest sequence number.
		reruns = n + 1
		rec.Seq, rec.CreatedAt = maxSeq+1, time.Now().UTC()
		err = d.store.CreateForgeCIRerun(ctx, rec)
		if err == nil {
			break
		}
		if !errors.Is(err, domain.ErrForgeCIRerunConflict) || attempt >= forgeRerunAttempts {
			return nil, err
		}
	}

	logger := d.logger.With("audit", "forge_checks_rerun", "actor", rec.ActorName, "actor_id", rec.ActorID,
		"repo", repo.Name, "upstream", ref.String(), "run_id", runID, "commit", run.HeadSHA, "rerun", rec.Seq)
	if err := ci.RerunFailedJobs(ctx, ref, runID); err != nil {
		logger.Warn("forge refused re-run of failed jobs", "err", err)
		// The re-run did not happen, so it does not count.
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer dcancel()
		if derr := d.store.DeleteForgeCIRerun(dctx, repo.ID, run.HeadSHA, rec.Seq); derr != nil {
			logger.Error("failed to release re-run slot", "err", derr)
		}
		return nil, err
	}
	logger.Info("re-ran failed jobs on the forge")
	return &ForgeRerunResult{Repo: repo.Name, RunID: runID, HeadSHA: run.HeadSHA, Reruns: reruns, MaxReruns: maxReruns}, nil
}
