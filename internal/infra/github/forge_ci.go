package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ForgeCI = (*Forge)(nil)

// Token permissions the CI endpoints need, named as in GitHub's fine-grained
// token settings.
const (
	permPullRequestsRead = "pull_requests:read"
	permChecksRead       = "checks:read"
	permStatusesRead     = "statuses:read"
	permActionsRead      = "actions:read"
	permActionsWrite     = "actions:write"
	permContentsRead     = "contents:read"
)

// actionsJobURL matches the html_url of a GitHub Actions check run.
var actionsJobURL = regexp.MustCompile(`/actions/runs/(\d+)/jobs?/(\d+)`)

// ciError maps GitHub statuses of CI requests to the forge port's errors.
// what names the object for not-found errors.
func ciError(err error, permission, what string) error {
	var status *StatusError
	if !errors.As(err, &status) {
		return err
	}
	switch status.Status {
	case http.StatusNotFound, http.StatusUnprocessableEntity:
		// GitHub also answers 404 when the token may not see the object.
		return fmt.Errorf("%w: %s (if it exists, the upstream token may lack %s)", domain.ErrForgeNotFound, what, permission)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: GitHub rejected the upstream token", domain.ErrForgeAccessDenied)
	case http.StatusForbidden:
		return &domain.ForgePermissionError{Permission: permission, Message: status.Message}
	}
	return err
}

func (f *Forge) token(ctx context.Context, repo domain.ForgeRepoRef) (string, error) {
	if f.tokens == nil {
		return "", nil
	}
	return f.tokens(ctx, repo)
}

func timePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// PullRequestHead implements domain.ForgeCI.
func (f *Forge) PullRequestHead(ctx context.Context, repo domain.ForgeRepoRef, number int) (string, error) {
	var pr struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if _, err := f.get(ctx, repo, repoPath(repo)+"/pulls/"+strconv.Itoa(number), nil, &pr); err != nil {
		return "", ciError(err, permPullRequestsRead, fmt.Sprintf("pull request #%d of %s", number, repo))
	}
	if pr.Head.SHA == "" {
		return "", fmt.Errorf("GitHub reported no head commit for pull request #%d", number)
	}
	return pr.Head.SHA, nil
}

type ghCheckRun struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	HTMLURL     string     `json:"html_url"`
	DetailsURL  string     `json:"details_url"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	App         *struct {
		Slug string `json:"slug"`
	} `json:"app"`
}

// ListChecks implements domain.ForgeCI with the commit's check runs (the
// latest attempt of each), its workflow runs without any job, and the latest
// commit status of each context. For GitHub Actions, a check run's ID is its
// job's ID and its URL names the workflow run. Tokens that may not read checks
// fall back to the Actions jobs of the commit. Tokens that may read checks but
// not Actions, or no commit statuses, get the list without those.
func (f *Forge) ListChecks(ctx context.Context, repo domain.ForgeRepoRef, sha string) ([]domain.ForgeCheck, error) {
	checks, err := f.listCheckRuns(ctx, repo, sha)
	var perm *domain.ForgePermissionError
	noChecks := errors.As(err, &perm)
	if err != nil && !noChecks {
		return nil, err
	}

	runs, err := f.listCommitRuns(ctx, repo, sha)
	switch {
	case err == nil:
	case !noChecks && errors.As(err, &perm):
		log.FromContext(ctx).Debug("workflow runs without jobs are not listed", "repo", repo, "sha", sha, "err", err)
	default:
		return nil, err
	}
	if noChecks {
		if checks, err = f.listActionsChecks(ctx, repo, runs); err != nil {
			return nil, err
		}
	}
	checks = append(checks, joblessRuns(runs, checks)...)

	statuses, err := f.listCommitStatuses(ctx, repo, sha)
	switch {
	case err == nil:
	case errors.As(err, &perm):
		log.FromContext(ctx).Debug("commit statuses are not listed", "repo", repo, "sha", sha, "err", err)
	default:
		return nil, err
	}
	checks = append(checks, statuses...)
	sortChecks(checks)
	return checks, nil
}

// joblessRuns returns a check for each workflow run that none of checks
// belongs to. GitHub makes no check run for a run without jobs, such as one
// that is still queued or that failed on a broken workflow file.
func joblessRuns(runs []ghRun, checks []domain.ForgeCheck) []domain.ForgeCheck {
	seen := make(map[int64]bool, len(runs))
	for _, c := range checks {
		seen[c.RunID] = true
	}
	var out []domain.ForgeCheck
	for _, run := range runs {
		if seen[run.ID] {
			continue
		}
		seen[run.ID] = true
		c := domain.ForgeCheck{Name: run.Name, Status: run.Status, RunID: run.ID, HTMLURL: run.HTMLURL, App: "github-actions"}
		if run.Conclusion != nil {
			c.Conclusion = *run.Conclusion
		}
		out = append(out, withState(c))
	}
	return out
}

// listCommitStatuses lists the latest commit status of each context, which
// external CI and deploy services set instead of check runs.
func (f *Forge) listCommitStatuses(ctx context.Context, repo domain.ForgeRepoRef, sha string) ([]domain.ForgeCheck, error) {
	var checks []domain.ForgeCheck
	for page := 1; ; page++ {
		if page > forgeMaxPages {
			return nil, fmt.Errorf("commit %s has more than %d statuses", sha, forgePerPage*forgeMaxPages)
		}
		var combined struct {
			Statuses []struct {
				ID        int64   `json:"id"`
				Context   string  `json:"context"`
				State     string  `json:"state"`
				TargetURL *string `json:"target_url"`
			} `json:"statuses"`
		}
		q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := f.get(ctx, repo, repoPath(repo)+"/commits/"+url.PathEscape(sha)+"/status", q, &combined)
		if err != nil {
			return nil, ciError(err, permStatusesRead, fmt.Sprintf("statuses of commit %s of %s", sha, repo))
		}
		for _, st := range combined.Statuses {
			c := domain.ForgeCheck{Name: st.Context, CheckID: st.ID, Status: "completed"}
			if st.TargetURL != nil {
				c.HTMLURL = *st.TargetURL
			}
			switch st.State {
			case "pending":
				c.Status = "in_progress"
			case "success":
				c.Conclusion = domain.ForgeCheckSuccess
			default: // failure and error; check runs have no "error" conclusion
				c.Conclusion = domain.ForgeCheckFailure
			}
			checks = append(checks, withState(c))
		}
		if !resp.HasNext {
			return checks, nil
		}
	}
}

// listCheckRuns lists the latest check runs of a commit.
func (f *Forge) listCheckRuns(ctx context.Context, repo domain.ForgeRepoRef, sha string) ([]domain.ForgeCheck, error) {
	var checks []domain.ForgeCheck
	for page := 1; ; page++ {
		if page > forgeMaxPages {
			return nil, fmt.Errorf("commit %s has more than %d checks", sha, forgePerPage*forgeMaxPages)
		}
		var list struct {
			CheckRuns []ghCheckRun `json:"check_runs"`
		}
		q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}, "filter": {"latest"}}
		resp, err := f.get(ctx, repo, repoPath(repo)+"/commits/"+url.PathEscape(sha)+"/check-runs", q, &list)
		if err != nil {
			return nil, ciError(err, permChecksRead, fmt.Sprintf("commit %s of %s", sha, repo))
		}
		for _, cr := range list.CheckRuns {
			c := domain.ForgeCheck{
				Name:        cr.Name,
				Status:      cr.Status,
				CheckID:     cr.ID,
				HTMLURL:     cr.HTMLURL,
				StartedAt:   timePtr(cr.StartedAt),
				CompletedAt: timePtr(cr.CompletedAt),
			}
			if cr.Conclusion != nil {
				c.Conclusion = *cr.Conclusion
			}
			if cr.App != nil {
				c.App = cr.App.Slug
			}
			for _, u := range []string{cr.HTMLURL, cr.DetailsURL} {
				if m := actionsJobURL.FindStringSubmatch(u); m != nil {
					c.RunID, _ = strconv.ParseInt(m[1], 10, 64)
					c.JobID, _ = strconv.ParseInt(m[2], 10, 64)
					break
				}
			}
			if c.JobID == 0 && c.App == "github-actions" {
				c.JobID = cr.ID
			}
			checks = append(checks, withState(c))
		}
		if !resp.HasNext {
			return checks, nil
		}
	}
}

func withState(c domain.ForgeCheck) domain.ForgeCheck {
	c.State = domain.ForgeCheckPending
	if c.Status == "completed" {
		c.State = c.Conclusion
	}
	return c
}

func sortChecks(checks []domain.ForgeCheck) {
	slices.SortStableFunc(checks, func(a, b domain.ForgeCheck) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return int(a.CheckID - b.CheckID)
	})
}

type ghRun struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	HeadSHA    string  `json:"head_sha"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
	RunAttempt int     `json:"run_attempt"`
	HTMLURL    string  `json:"html_url"`
	// HeadBranch is a branch or a tag.
	HeadBranch     *string   `json:"head_branch"`
	Repository     *ghRepoID `json:"repository"`
	HeadRepository *ghRepoID `json:"head_repository"`
}

type ghRepoID struct {
	ID int64 `json:"id"`
}

func (r ghRun) domain() *domain.ForgeRun {
	out := &domain.ForgeRun{ID: r.ID, Name: r.Name, HeadSHA: r.HeadSHA, Status: r.Status, Attempt: r.RunAttempt, HTMLURL: r.HTMLURL}
	if r.Conclusion != nil {
		out.Conclusion = *r.Conclusion
	}
	// A deleted fork is null.
	if r.HeadBranch != nil && r.Repository != nil && r.HeadRepository != nil &&
		r.Repository.ID != 0 && r.Repository.ID == r.HeadRepository.ID {
		out.HeadRef = *r.HeadBranch
	}
	return out
}

type ghStep struct {
	Number      int        `json:"number"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

type ghJob struct {
	ID          int64      `json:"id"`
	RunID       int64      `json:"run_id"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	HeadSHA     string     `json:"head_sha"`
	HTMLURL     string     `json:"html_url"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	Steps       []ghStep   `json:"steps"`
}

func (j ghJob) domain() *domain.ForgeJob {
	out := &domain.ForgeJob{
		ID: j.ID, RunID: j.RunID, Name: j.Name, Status: j.Status, HeadSHA: j.HeadSHA, HTMLURL: j.HTMLURL,
		StartedAt: timePtr(j.StartedAt), CompletedAt: timePtr(j.CompletedAt), Steps: []domain.ForgeJobStep{},
	}
	if j.Conclusion != nil {
		out.Conclusion = *j.Conclusion
	}
	for _, s := range j.Steps {
		step := domain.ForgeJobStep{Number: s.Number, Name: s.Name, Status: s.Status, StartedAt: timePtr(s.StartedAt), CompletedAt: timePtr(s.CompletedAt)}
		if s.Conclusion != nil {
			step.Conclusion = *s.Conclusion
		}
		out.Steps = append(out.Steps, step)
	}
	return out
}

// listCommitRuns lists the workflow runs of a commit.
func (f *Forge) listCommitRuns(ctx context.Context, repo domain.ForgeRepoRef, sha string) ([]ghRun, error) {
	what := fmt.Sprintf("workflow runs of commit %s of %s", sha, repo)
	var runs []ghRun
	for page := 1; ; page++ {
		if page > forgeMaxPages {
			return nil, fmt.Errorf("commit %s has more than %d workflow runs", sha, forgePerPage*forgeMaxPages)
		}
		var list struct {
			WorkflowRuns []ghRun `json:"workflow_runs"`
		}
		q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}, "head_sha": {sha}}
		resp, err := f.get(ctx, repo, repoPath(repo)+"/actions/runs", q, &list)
		if err != nil {
			return nil, ciError(err, permChecksRead+" or "+permActionsRead, what)
		}
		runs = append(runs, list.WorkflowRuns...)
		if !resp.HasNext {
			return runs, nil
		}
	}
}

// listActionsChecks lists the latest jobs of workflow runs.
func (f *Forge) listActionsChecks(ctx context.Context, repo domain.ForgeRepoRef, runs []ghRun) ([]domain.ForgeCheck, error) {
	var checks []domain.ForgeCheck
	for _, run := range runs {
		for page := 1; ; page++ {
			if page > forgeMaxPages {
				return nil, fmt.Errorf("workflow run %d has more than %d jobs", run.ID, forgePerPage*forgeMaxPages)
			}
			var list struct {
				Jobs []ghJob `json:"jobs"`
			}
			q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}, "filter": {"latest"}}
			resp, err := f.get(ctx, repo, repoPath(repo)+"/actions/runs/"+strconv.FormatInt(run.ID, 10)+"/jobs", q, &list)
			if err != nil {
				return nil, ciError(err, permActionsRead, fmt.Sprintf("jobs of workflow run %d of %s", run.ID, repo))
			}
			for _, j := range list.Jobs {
				c := domain.ForgeCheck{
					Name: j.Name, Status: j.Status, CheckID: j.ID, RunID: j.RunID, JobID: j.ID, HTMLURL: j.HTMLURL,
					App: "github-actions", StartedAt: timePtr(j.StartedAt), CompletedAt: timePtr(j.CompletedAt),
				}
				if j.Conclusion != nil {
					c.Conclusion = *j.Conclusion
				}
				checks = append(checks, withState(c))
			}
			if !resp.HasNext {
				break
			}
		}
	}
	return checks, nil
}

// GetJob implements domain.ForgeCI.
func (f *Forge) GetJob(ctx context.Context, repo domain.ForgeRepoRef, jobID int64) (*domain.ForgeJob, error) {
	var j ghJob
	if _, err := f.get(ctx, repo, repoPath(repo)+"/actions/jobs/"+strconv.FormatInt(jobID, 10), nil, &j); err != nil {
		return nil, ciError(err, permActionsRead, fmt.Sprintf("job %d of %s", jobID, repo))
	}
	return j.domain(), nil
}

// JobLog implements domain.ForgeCI. GitHub redirects to a short-lived
// download URL on another host, which is fetched without the token.
func (f *Forge) JobLog(ctx context.Context, repo domain.ForgeRepoRef, jobID, maxBytes int64) ([]byte, bool, error) {
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, false, err
	}
	what := fmt.Sprintf("log of job %d of %s", jobID, repo)
	location, err := f.client.Redirect(ctx, Request{Path: repoPath(repo) + "/actions/jobs/" + strconv.FormatInt(jobID, 10) + "/logs", Token: token})
	if err != nil {
		return nil, false, ciError(err, permActionsRead, what)
	}
	data, truncated, err := f.client.Download(ctx, location, maxBytes)
	if err != nil {
		var status *StatusError
		if errors.As(err, &status) && (status.Status == http.StatusNotFound || status.Status == http.StatusGone) {
			return nil, false, fmt.Errorf("%w: %s (it may have expired)", domain.ErrForgeNotFound, what)
		}
		return nil, false, err
	}
	return data, truncated, nil
}

// GetRun implements domain.ForgeCI.
func (f *Forge) GetRun(ctx context.Context, repo domain.ForgeRepoRef, runID int64) (*domain.ForgeRun, error) {
	var r ghRun
	if _, err := f.get(ctx, repo, repoPath(repo)+"/actions/runs/"+strconv.FormatInt(runID, 10), nil, &r); err != nil {
		return nil, ciError(err, permActionsRead, fmt.Sprintf("workflow run %d of %s", runID, repo))
	}
	return r.domain(), nil
}

// IsBranch implements domain.ForgeCI.
func (f *Forge) IsBranch(ctx context.Context, repo domain.ForgeRepoRef, name string) (bool, error) {
	// The branch comes first: a token that cannot see refs gets 404 for it, too.
	branch, err := f.hasRef(ctx, repo, "heads/", name)
	if err != nil || !branch {
		return false, err
	}
	tag, err := f.hasRef(ctx, repo, "tags/", name)
	return err == nil && !tag, err
}

// hasRef reports whether the repository has a ref, where kind is "heads/" or
// "tags/".
func (f *Forge) hasRef(ctx context.Context, repo domain.ForgeRepoRef, kind, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	var got struct {
		Ref string `json:"ref"`
	}
	_, err := f.get(ctx, repo, repoPath(repo)+"/git/ref/"+kind+escapeRef(name), nil, &got)
	var status *StatusError
	if errors.As(err, &status) && status.Status == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, ciError(err, permContentsRead, fmt.Sprintf("ref %s%s of %s", kind, name, repo))
	}
	return got.Ref == "refs/"+kind+name, nil
}

// escapeRef escapes the name of a branch or tag for a URL path.
func escapeRef(name string) string {
	segments := strings.Split(name, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return strings.Join(segments, "/")
}

// RerunFailedJobs implements domain.ForgeCI.
func (f *Forge) RerunFailedJobs(ctx context.Context, repo domain.ForgeRepoRef, runID int64) error {
	token, err := f.token(ctx, repo)
	if err != nil {
		return err
	}
	path := repoPath(repo) + "/actions/runs/" + strconv.FormatInt(runID, 10) + "/rerun-failed-jobs"
	if _, err := f.client.Post(ctx, Request{Path: path, Token: token}, nil); err != nil {
		var status *StatusError
		if errors.As(err, &status) && status.Status == http.StatusForbidden && strings.Contains(strings.ToLower(status.Message), "already running") {
			return fmt.Errorf("%w: %s", domain.ErrForgeCIRunInProgress, status.Message)
		}
		return ciError(err, permActionsWrite, fmt.Sprintf("workflow run %d of %s", runID, repo))
	}
	return nil
}
