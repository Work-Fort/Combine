package backend

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	itemIssue   = "issue"
	itemPull    = "pull_request"
	itemCommit  = "commit_runs"
	itemRelease = "release"

	stateOpen   = "open"
	stateClosed = "closed"

	backfillRuns     = 20
	backfillReleases = 5
	backfillPages    = 10
	listPages        = 20
	runPages         = 10
	releasesPerPage  = 30

	// GitHub timestamps have one-second resolution, so a review sent right
	// after we looked may leave updated_at unchanged. Look again until the
	// pull request has been quiet this long.
	reviewSettle = 5 * time.Second

	// Runs that fell off the first page are checked one by one, less often.
	strayRunRetry = 5 * time.Minute
	// GitHub cancels workflow runs after 35 days.
	maxRunAge = 36 * 24 * time.Hour
	// Scheduled workflows keep adding runs to an idle branch's last commit.
	maxRunsPerCommit = 300
	// How long to wait for a release workflow to succeed.
	releaseWindow = 7 * 24 * time.Hour
)

type ghUser struct {
	Login string `json:"login"`
}

func login(u *ghUser) string {
	if u == nil {
		return ""
	}
	return u.Login
}

type ghRepo struct {
	FullName string `json:"full_name"`
}

func unix(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

func fromUnix(sec int64) time.Time { return time.Unix(sec, 0).UTC() }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// headRepo names the repo a branch lives in. Our own repo is always reported
// as upstream_repo, even if GitHub now spells or names it differently, so that
// readers can tell trunk from a fork by comparing the two.
func (rp *repoPoll) headRepo(head, base *ghRepo) string {
	if head == nil {
		return ""
	}
	if strings.EqualFold(head.FullName, rp.full) || base != nil && head.FullName != "" && strings.EqualFold(head.FullName, base.FullName) {
		return rp.full
	}
	return head.FullName
}

// ---------------------------------------------------------------------------
// Issues
// ---------------------------------------------------------------------------

type ghIssue struct {
	Number            int64           `json:"number"`
	Title             string          `json:"title"`
	State             string          `json:"state"`
	StateReason       string          `json:"state_reason"`
	HTMLURL           string          `json:"html_url"`
	User              *ghUser         `json:"user"`
	ClosedBy          *ghUser         `json:"closed_by"`
	AuthorAssociation string          `json:"author_association"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	ClosedAt          *time.Time      `json:"closed_at"`
	PullRequest       json.RawMessage `json:"pull_request"`
}

type issueState struct {
	State    string `json:"state"`
	ClosedAt int64  `json:"closed_at,omitempty"`
}

func (rp *repoPoll) pollIssues(ctx context.Context) error {
	q := url.Values{"sort": {"updated"}, "direction": {"desc"}}
	pages := listPages
	if rp.first {
		q.Set("state", "open")
		pages = backfillPages
	} else {
		q.Set("state", "all")
		q.Set("since", fromUnix(rp.st.Cursor).Add(-pollOverlap).Format(time.RFC3339))
	}
	issues, res, err := list(ctx, rp, rp.path+"/issues", q, pages, decodeArray[ghIssue], nil)
	if err != nil {
		return err
	}
	for _, is := range slices.Backward(issues) {
		rp.st.Cursor = max(rp.st.Cursor, is.UpdatedAt.Unix())
		if is.PullRequest != nil {
			continue
		}
		if err := rp.issue(ctx, &is); err != nil {
			return err
		}
	}
	if rp.first {
		rp.st.Cursor = res.date
	}
	rp.done(res.date)
	return nil
}

func (rp *repoPoll) issue(ctx context.Context, is *ghIssue) error {
	key := itoa(is.Number)
	var prev issueState
	known, err := rp.loadItem(ctx, itemIssue, key, &prev)
	if err != nil {
		return err
	}
	cur := issueState{State: is.State, ClosedAt: unix(is.ClosedAt)}
	if known && cur == prev {
		return nil
	}

	emit := func(action string, at int64, actor, suffix string) {
		rp.emit(domain.UpstreamEvent{
			ID: "github:issue:" + key + ":" + action + suffix, Type: "issue", Action: action,
			OccurredAt: fromUnix(at), Backfill: rp.first, Actor: actor,
			AuthorAssociation: is.AuthorAssociation, URL: is.HTMLURL, Title: is.Title, Number: is.Number,
		})
	}
	created, updated, floor := is.CreatedAt.Unix(), is.UpdatedAt.Unix(), rp.floor()
	isNew := rp.first || !known && created >= floor
	if isNew {
		emit("opened", created, login(is.User), "")
	}
	if cur.State == stateOpen {
		if known && prev.State == stateClosed || !known && !isNew && is.StateReason == "reopened" {
			emit("reopened", updated, "", ":"+itoa(updated))
		}
	} else {
		if known && prev.State == stateClosed {
			// Reopened and closed again between two polls.
			emit("reopened", cur.ClosedAt, "", ":"+itoa(cur.ClosedAt))
		}
		if known || cur.ClosedAt >= floor {
			emit("closed", cur.ClosedAt, login(is.ClosedBy), ":"+itoa(cur.ClosedAt))
		}
	}
	return rp.saveItem(itemIssue, key, cur.State == stateOpen, cur)
}

// ---------------------------------------------------------------------------
// Pull requests and reviews
// ---------------------------------------------------------------------------

type ghRef struct {
	Ref  string  `json:"ref"`
	SHA  string  `json:"sha"`
	Repo *ghRepo `json:"repo"`
}

type ghPull struct {
	Number            int64      `json:"number"`
	Title             string     `json:"title"`
	State             string     `json:"state"`
	HTMLURL           string     `json:"html_url"`
	User              *ghUser    `json:"user"`
	MergedBy          *ghUser    `json:"merged_by"` // single-PR responses only
	AuthorAssociation string     `json:"author_association"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	ClosedAt          *time.Time `json:"closed_at"`
	MergedAt          *time.Time `json:"merged_at"`
	MergeCommitSHA    string     `json:"merge_commit_sha"`
	Head              ghRef      `json:"head"`
	Base              ghRef      `json:"base"`
}

type pullState struct {
	State     string `json:"state"`
	Head      string `json:"head"`
	ClosedAt  int64  `json:"closed_at,omitempty"`
	UpdatedAt int64  `json:"updated_at"`
	Title     string `json:"title,omitempty"`

	// Reviews submitted from ReviewsFrom on are events, once each.
	ReviewsPending bool    `json:"reviews_pending,omitempty"`
	ReviewsFrom    int64   `json:"reviews_from"`
	SeenReviews    []int64 `json:"seen_reviews,omitempty"`
}

func (s *pullState) active() bool { return s.State == stateOpen || s.ReviewsPending }

func (rp *repoPoll) pollPullRequests(ctx context.Context) error {
	q := url.Values{"sort": {"updated"}, "direction": {"desc"}}
	floor := rp.floor()
	pages := listPages
	var stop func(*ghPull) bool
	if rp.first {
		q.Set("state", "open")
		pages = backfillPages
	} else {
		q.Set("state", "all")
		// This endpoint has no since parameter.
		stop = func(pr *ghPull) bool { return pr.UpdatedAt.Unix() < floor }
	}
	pulls, res, err := list(ctx, rp, rp.path+"/pulls", q, pages, decodeArray[ghPull], stop)
	if err != nil {
		return err
	}
	if rp.first {
		floor = res.date
		rp.st.Incomplete = res.truncated
	}
	for _, pr := range slices.Backward(pulls) {
		if !rp.first && pr.UpdatedAt.Unix() < floor {
			continue
		}
		if err := rp.pull(ctx, &pr, floor); err != nil {
			return err
		}
	}
	rp.done(res.date)
	return nil
}

func (rp *repoPoll) pull(ctx context.Context, pr *ghPull, floor int64) error {
	key := itoa(pr.Number)
	var prev pullState
	known, err := rp.loadItem(ctx, itemPull, key, &prev)
	if err != nil {
		return err
	}
	cur := pullState{
		State: pr.State, Head: pr.Head.SHA, ClosedAt: unix(pr.ClosedAt), UpdatedAt: pr.UpdatedAt.Unix(),
		Title: cleanText(pr.Title, maxPollTitleLen), ReviewsPending: !rp.first, ReviewsFrom: floor,
	}
	if known {
		if cur.UpdatedAt == prev.UpdatedAt && cur.State == prev.State && cur.Head == prev.Head && cur.ClosedAt == prev.ClosedAt {
			return nil
		}
		cur.ReviewsFrom, cur.SeenReviews = prev.ReviewsFrom, prev.SeenReviews
	}

	emit := func(action string, at int64, actor, sha, suffix string) {
		rp.emit(domain.UpstreamEvent{
			ID: "github:pr:" + key + ":" + action + suffix, Type: "pull_request", Action: action,
			OccurredAt: fromUnix(at), Backfill: rp.first, Actor: actor,
			AuthorAssociation: pr.AuthorAssociation, URL: pr.HTMLURL, Title: pr.Title, Number: pr.Number,
			CommitSHA: sha, Branch: pr.Head.Ref, HeadRepo: rp.headRepo(pr.Head.Repo, pr.Base.Repo),
			TargetBranch: pr.Base.Ref,
		})
	}
	created := pr.CreatedAt.Unix()
	isNew := rp.first || !known && created >= floor
	if isNew {
		emit("opened", created, login(pr.User), pr.Head.SHA, "")
	}
	if known && prev.Head != cur.Head {
		at := cur.UpdatedAt
		if cur.ClosedAt != 0 {
			at = min(at, cur.ClosedAt)
		}
		emit("updated", at, "", pr.Head.SHA, ":"+pr.Head.SHA+":"+itoa(cur.UpdatedAt))
	}
	if cur.State == stateOpen {
		// Every open PR is known from the first poll on, so an unknown one
		// that existed at the last poll must have been closed then.
		wasClosed := !known && !isNew && !rp.st.Incomplete && created < rp.st.SeenThrough-int64(pollOverlap/time.Second)
		if known && prev.State == stateClosed || wasClosed {
			emit("reopened", cur.UpdatedAt, "", pr.Head.SHA, ":"+itoa(cur.UpdatedAt))
		}
	} else if (known || cur.ClosedAt >= floor) && (prev.State != stateClosed || prev.ClosedAt != cur.ClosedAt) {
		if prev.State == stateClosed {
			emit("reopened", cur.ClosedAt, "", pr.Head.SHA, ":"+itoa(cur.ClosedAt))
		}
		if err := rp.pullClosed(ctx, pr, key, emit); err != nil {
			return err
		}
	}
	return rp.saveItem(itemPull, key, cur.active(), cur)
}

// pullClosed emits merged or closed. Listings do not say who did it, so look
// that up; without permission for the lookup the actor stays empty.
func (rp *repoPoll) pullClosed(ctx context.Context, pr *ghPull, key string, emit func(action string, at int64, actor, sha, suffix string)) error {
	if pr.MergedAt != nil {
		if !rp.first {
			rp.merged = append(rp.merged, UpstreamMergedPR{
				SourceBranch: pr.Head.Ref, TargetBranch: pr.Base.Ref, HeadSHA: pr.Head.SHA,
				Fork: rp.headRepo(pr.Head.Repo, pr.Base.Repo) != rp.full, MergedAt: *pr.MergedAt,
			})
		}
		detail := ghPull{MergeCommitSHA: pr.MergeCommitSHA}
		if _, err := rp.get(ctx, rp.path+"/pulls/"+key, nil, "", &detail); err != nil && !isDenied(err) {
			return err
		}
		emit("merged", pr.MergedAt.Unix(), login(detail.MergedBy), detail.MergeCommitSHA, "")
		return nil
	}
	var detail ghIssue
	if _, err := rp.get(ctx, rp.path+"/issues/"+key, nil, "", &detail); err != nil && !isDenied(err) {
		return err
	}
	closed := unix(pr.ClosedAt)
	emit("closed", closed, login(detail.ClosedBy), pr.Head.SHA, ":"+itoa(closed))
	return nil
}

type ghReview struct {
	ID                int64      `json:"id"`
	User              *ghUser    `json:"user"`
	State             string     `json:"state"`
	HTMLURL           string     `json:"html_url"`
	AuthorAssociation string     `json:"author_association"`
	SubmittedAt       *time.Time `json:"submitted_at"`
	CommitID          string     `json:"commit_id"`
}

var reviewResults = map[string]string{
	"APPROVED":          "approved",
	"CHANGES_REQUESTED": "changes_requested",
	"COMMENTED":         "commented",
}

// pollReviews fetches reviews of the pull requests that changed.
func (rp *repoPoll) pollReviews(ctx context.Context) error {
	items, err := rp.p.store.ListActiveUpstreamItems(ctx, rp.repo.ID, itemPull)
	if err != nil {
		return err
	}
	rp.batch.partial = true
	for _, it := range items {
		var pr pullState
		if err := json.Unmarshal([]byte(it.Data), &pr); err != nil {
			return fmt.Errorf("decode pull request %s: %w", it.Key, err)
		}
		if !pr.ReviewsPending {
			continue
		}
		if err := rp.reviews(ctx, it.Key, &pr); err != nil {
			return err
		}
	}
	rp.done(rp.p.now().Unix())
	return nil
}

func (rp *repoPoll) reviews(ctx context.Context, key string, pr *pullState) error {
	number, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return err
	}
	var date time.Time
	var reviews []ghReview
	for page := 1; page <= listPages; page++ {
		var entries []ghReview
		q := url.Values{"per_page": {strconv.Itoa(githubPerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := rp.get(ctx, rp.path+"/pulls/"+key+"/reviews", q, "", &entries)
		if isMissing(err) {
			pr.ReviewsPending = false
			return rp.saveItem(itemPull, key, pr.active(), pr)
		}
		if err != nil {
			return err
		}
		if page == 1 {
			date = resp.Date
		}
		reviews = append(reviews, entries...)
		if !resp.HasNext {
			break
		}
	}
	for _, r := range reviews {
		if r.SubmittedAt == nil || r.SubmittedAt.Unix() < pr.ReviewsFrom || slices.Contains(pr.SeenReviews, r.ID) {
			continue
		}
		pr.SeenReviews = append(pr.SeenReviews, r.ID)
		result, ok := reviewResults[r.State]
		if !ok {
			continue // dismissed before we saw its verdict
		}
		rp.emit(domain.UpstreamEvent{
			ID: "github:review:" + itoa(r.ID), Type: "review", Action: "submitted", Result: result,
			OccurredAt: *r.SubmittedAt, Actor: login(r.User), AuthorAssociation: r.AuthorAssociation,
			URL: r.HTMLURL, Title: pr.Title, CommitSHA: r.CommitID, Number: number,
		})
	}
	pr.ReviewsPending = date.Sub(fromUnix(pr.UpdatedAt)) < reviewSettle
	return rp.saveItem(itemPull, key, pr.active(), pr)
}

// ---------------------------------------------------------------------------
// Workflow runs and the overall CI result
// ---------------------------------------------------------------------------

type ghRun struct {
	ID              int64     `json:"id"`
	WorkflowID      int64     `json:"workflow_id"`
	Name            string    `json:"name"`
	Path            string    `json:"path"`
	Event           string    `json:"event"`
	Status          string    `json:"status"`
	Conclusion      string    `json:"conclusion"`
	RunAttempt      int64     `json:"run_attempt"`
	HTMLURL         string    `json:"html_url"`
	HeadBranch      string    `json:"head_branch"`
	HeadSHA         string    `json:"head_sha"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	RunStartedAt    time.Time `json:"run_started_at"`
	Actor           *ghUser   `json:"actor"`
	TriggeringActor *ghUser   `json:"triggering_actor"`
	HeadRepository  *ghRepo   `json:"head_repository"`
	Repository      *ghRepo   `json:"repository"`
}

func (r *ghRun) name() string {
	if r.Name != "" {
		return r.Name
	}
	return r.Path
}

// finished is false for runs awaiting approval: GitHub reports those as
// completed with conclusion action_required, then runs the same attempt.
func (r *ghRun) finished() bool {
	return r.Status == "completed" && r.Conclusion != "action_required"
}

func (r *ghRun) started() bool {
	return r.finished() && r.Conclusion != "skipped" || r.Status == "in_progress"
}

func (r *ghRun) startedAt() int64 {
	if r.RunStartedAt.IsZero() {
		return r.CreatedAt.Unix()
	}
	return r.RunStartedAt.Unix()
}

func (r *ghRun) actor() string {
	if a := login(r.TriggeringActor); a != "" {
		return a
	}
	return login(r.Actor)
}

func failedConclusion(c string) bool {
	return c == "failure" || c == "timed_out" || c == "startup_failure"
}

// isRelease reports whether r is a run of the repo's release workflow, which
// may be named by its name or file name. Runs for pull requests and forks
// only test that workflow; they never release.
func (rp *repoPoll) isRelease(r *ghRun) bool {
	wf := rp.repo.UpstreamReleaseWorkflow
	if wf == "" {
		wf = domain.DefaultUpstreamReleaseWorkflow
	}
	file, _, _ := strings.Cut(r.Path, "@")
	if !strings.EqualFold(r.Name, wf) && !strings.HasSuffix(file, "/"+wf) {
		return false
	}
	return rp.headRepo(r.HeadRepository, r.Repository) == rp.full && !strings.HasPrefix(r.Event, "pull_request")
}

type runState struct {
	Attempt    int64  `json:"attempt"`
	Finished   bool   `json:"finished,omitempty"`
	Started    bool   `json:"started,omitempty"`
	Result     string `json:"result,omitempty"`
	WorkflowID int64  `json:"workflow_id,omitempty"` // 0 if stored by an older version
	Name       string `json:"name"`
	URL        string `json:"url"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
	CheckedAt  int64  `json:"checked_at,omitempty"`
}

// sameWorkflow compares workflow ids, because two workflow files may share a
// name. The name has to do if either run was stored without an id.
func (r *runState) sameWorkflow(o *runState) bool {
	if r.WorkflowID != 0 && o.WorkflowID != 0 {
		return r.WorkflowID == o.WorkflowID
	}
	return r.Name == o.Name
}

// commitState is the set of known runs of one commit on one branch.
type commitState struct {
	HeadRepo string              `json:"head_repo"`
	Branch   string              `json:"branch"`
	SHA      string              `json:"sha"`
	Runs     map[int64]*runState `json:"runs"`
	Result   string              `json:"result,omitempty"`
	Emitted  int                 `json:"emitted,omitempty"`
	changed  bool                // saw a new or changed run in this poll
	dirty    bool                // must be stored
	pending  bool                // no result decided yet
}

func commitKey(headRepo, branch, sha string) string {
	h := sha256.Sum256([]byte(headRepo + "\x00" + branch))
	return fmt.Sprintf("%s:%x", sha, h[:6])
}

func (c *commitState) finished() bool {
	for _, r := range c.Runs {
		if !r.Finished {
			return false
		}
	}
	return true
}

func (c *commitState) lastUpdate() int64 {
	var t int64
	for _, r := range c.Runs {
		t = max(t, r.UpdatedAt)
	}
	return t
}

// result is the commit's overall result and the runs that decided it, oldest
// first. A failed run decides before a cancelled one, and that before a
// successful one. The result is empty if there are none of these.
func (c *commitState) result() (string, []*runState) {
	var failed, cancelled, succeeded []*runState
	for _, id := range slices.Sorted(maps.Keys(c.Runs)) {
		r := c.Runs[id]
		switch {
		case failedConclusion(r.Result):
			failed = append(failed, r)
		case r.Result == "cancelled" && !c.replaced(id):
			cancelled = append(cancelled, r)
		case r.Result == "success":
			succeeded = append(succeeded, r)
		}
	}
	switch {
	case len(failed) > 0:
		return "failure", failed
	case len(cancelled) > 0:
		return "cancelled", cancelled
	case len(succeeded) > 0:
		return "success", succeeded
	}
	return "", nil
}

// replaced reports whether a newer run of the same workflow exists, whatever
// its result.
func (c *commitState) replaced(id int64) bool {
	r := c.Runs[id]
	for oid, o := range c.Runs {
		newer := o.CreatedAt > r.CreatedAt || o.CreatedAt == r.CreatedAt && oid > id
		if newer && o.sameWorkflow(r) {
			return true
		}
	}
	return false
}

// trim forgets the oldest runs of a commit that has very many.
func (c *commitState) trim() {
	if len(c.Runs) <= maxRunsPerCommit {
		return
	}
	ids := slices.Sorted(maps.Keys(c.Runs))
	for _, id := range ids[:len(ids)-maxRunsPerCommit] {
		delete(c.Runs, id)
	}
}

func decodeRuns(raw json.RawMessage) ([]ghRun, error) {
	var out struct {
		WorkflowRuns []ghRun `json:"workflow_runs"`
	}
	err := json.Unmarshal(raw, &out)
	return out.WorkflowRuns, err
}

func (rp *repoPoll) pollWorkflowRuns(ctx context.Context) error {
	floor := rp.floor()
	pages := runPages
	if rp.first {
		pages = 1
	}
	runs, res, err := list(ctx, rp, rp.path+"/actions/runs", url.Values{"exclude_pull_requests": {"true"}}, pages,
		decodeRuns, func(r *ghRun) bool { return r.CreatedAt.Unix() < floor })
	if err != nil {
		return err
	}
	if !res.notModified {
		rp.st.PageFloor = 0
		if res.hasMore && res.firstPage > 0 {
			rp.st.PageFloor = runs[res.firstPage-1].CreatedAt.Unix()
		}
	}

	// Commits still waiting for runs.
	commits := make(map[string]*commitState)
	items, err := rp.p.store.ListActiveUpstreamItems(ctx, rp.repo.ID, itemCommit)
	if err != nil {
		return err
	}
	for _, it := range items {
		c := &commitState{}
		if err := json.Unmarshal([]byte(it.Data), c); err != nil {
			return fmt.Errorf("decode commit %s: %w", it.Key, err)
		}
		c.pending = true
		commits[it.Key] = c
	}

	// Group the listed runs by commit, skipping commits that are history.
	listed := make(map[int64]bool, len(runs))
	groups := make(map[string][]*ghRun)
	recent := make(map[int64]bool)
	var keys []string
	for i := range runs {
		r := &runs[i]
		if listed[r.ID] {
			continue // moved between pages while we read them
		}
		listed[r.ID] = true
		if rp.first && len(listed) <= backfillRuns {
			recent[r.ID] = true
		}
		key := commitKey(rp.headRepo(r.HeadRepository, r.Repository), r.HeadBranch, r.HeadSHA)
		if groups[key] == nil {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], r)
	}
	for _, key := range slices.Backward(keys) {
		group := groups[key]
		c := commits[key]
		if c == nil {
			c = &commitState{}
			known, err := rp.loadItem(ctx, itemCommit, key, c)
			if err != nil {
				return err
			}
			if !known {
				relevant := slices.ContainsFunc(group, func(r *ghRun) bool {
					return recent[r.ID] || !rp.first && max(r.startedAt(), r.UpdatedAt.Unix()) >= floor
				})
				if !relevant {
					continue
				}
				c = &commitState{
					HeadRepo: rp.headRepo(group[0].HeadRepository, group[0].Repository),
					Branch:   group[0].HeadBranch, SHA: group[0].HeadSHA,
					Runs: make(map[int64]*runState),
				}
			}
			commits[key] = c
		}
		for _, r := range slices.Backward(group) {
			if err := rp.run(ctx, c, r, floor, recent[r.ID]); err != nil {
				return err
			}
		}
	}

	if err := rp.strayRuns(ctx, commits, listed, res.notModified, floor); err != nil {
		return err
	}

	for _, key := range slices.Sorted(maps.Keys(commits)) {
		c := commits[key]
		rp.settle(key, c, res.date)
		if c.dirty {
			c.trim()
			if err := rp.saveItem(itemCommit, key, c.pending, c); err != nil {
				return err
			}
		}
	}
	rp.done(res.date)
	return nil
}

// run merges one listed run into its commit and emits its events.
func (rp *repoPoll) run(ctx context.Context, c *commitState, r *ghRun, floor int64, backfill bool) error {
	attempt := max(r.RunAttempt, 1)
	prev := c.Runs[r.ID]
	if prev != nil && (attempt < prev.Attempt || r.UpdatedAt.Unix() < prev.UpdatedAt) {
		return nil // an older answer than the one we have
	}
	cur := &runState{
		Attempt: attempt, WorkflowID: r.WorkflowID, Name: cleanText(r.name(), maxPollNameLen), URL: r.HTMLURL,
		CreatedAt: r.CreatedAt.Unix(), UpdatedAt: r.UpdatedAt.Unix(),
		Started: r.started(), Finished: r.finished(),
	}
	if cur.Finished {
		cur.Result = r.Conclusion
	}
	same := prev != nil && prev.Attempt == attempt
	if same && prev.Started == cur.Started && prev.Finished == cur.Finished && prev.Result == cur.Result {
		if prev.WorkflowID == 0 && cur.WorkflowID != 0 {
			// Stored by an older version. Not a change, so the commit's
			// result is not decided again.
			prev.WorkflowID, c.dirty = cur.WorkflowID, true
		}
		return nil
	}
	c.Runs[r.ID] = cur
	c.changed, c.dirty, c.pending = true, true, true

	wanted := func(at int64) bool {
		if rp.first {
			return backfill
		}
		return prev != nil || at >= floor
	}
	emit := func(action, result string, at int64) {
		rp.emit(domain.UpstreamEvent{
			ID:   fmt.Sprintf("github:run:%d:%d:%s", r.ID, attempt, action),
			Type: "workflow_run", Action: action, Result: result,
			OccurredAt: fromUnix(at), Backfill: rp.first, Actor: r.actor(), URL: r.HTMLURL, Title: r.name(),
			CommitSHA: r.HeadSHA, Branch: r.HeadBranch, HeadRepo: c.HeadRepo, RunID: r.ID, RunAttempt: attempt,
		})
	}
	if at := r.startedAt(); cur.Started && !(same && prev.Started) && wanted(at) {
		emit("started", "", at)
	}
	if at := r.UpdatedAt.Unix(); cur.Finished && !(same && prev.Finished) && wanted(at) {
		emit("completed", r.Conclusion, at)
		if failedConclusion(r.Conclusion) && rp.isRelease(r) {
			// The workflow may fail before it creates a release, so this
			// cannot wait for one to show up.
			tag, err := rp.tagOf(ctx, r)
			if err != nil {
				return err
			}
			rp.releaseFailed(r, tag, rp.first)
		}
	}
	return nil
}

// strayRuns checks on unfinished runs that the listing does not cover.
func (rp *repoPoll) strayRuns(ctx context.Context, commits map[string]*commitState, listed map[int64]bool, notModified bool, floor int64) error {
	now := rp.p.now().Unix()
	for _, c := range commits {
		for id, r := range c.Runs {
			if r.Finished || listed[id] || notModified && r.CreatedAt >= rp.st.PageFloor ||
				now-r.CheckedAt < int64(strayRunRetry/time.Second) {
				continue
			}
			var run ghRun
			_, err := rp.get(ctx, rp.path+"/actions/runs/"+itoa(id), url.Values{"exclude_pull_requests": {"true"}}, "", &run)
			if isMissing(err) {
				delete(c.Runs, id)
				c.changed, c.dirty = true, true
				continue
			}
			if err != nil {
				return err
			}
			r.CheckedAt = now
			c.dirty = true
			if err := rp.run(ctx, c, &run, floor, false); err != nil {
				return err
			}
			c.Runs[id].CheckedAt = now
		}
	}
	return nil
}

// settle decides a commit's overall result once all its runs have finished
// and a further poll showed nothing new.
func (rp *repoPoll) settle(key string, c *commitState, date int64) {
	if !c.pending {
		return
	}
	if !c.finished() {
		if date-c.lastUpdate() > int64(maxRunAge/time.Second) {
			c.pending, c.dirty = false, true
		}
		return
	}
	if c.changed && !rp.first {
		return
	}
	c.pending, c.dirty = false, true
	result, deciding := c.result()
	if result == "" || result == c.Result {
		return
	}
	c.Result = result
	c.Emitted++

	// Link to the newest run that decided the result, and name them all.
	link := deciding[len(deciding)-1].URL
	var names []string
	for _, r := range deciding {
		if !slices.Contains(names, r.Name) {
			names = append(names, r.Name)
		}
	}
	rp.emit(domain.UpstreamEvent{
		ID: fmt.Sprintf("github:ci:%s:%d", key, c.Emitted), Type: "ci", Action: "completed", Result: result,
		OccurredAt: fromUnix(c.lastUpdate()), Backfill: rp.first, URL: link, Title: strings.Join(names, ", "),
		CommitSHA: c.SHA, Branch: c.Branch, HeadRepo: c.HeadRepo,
	})
}

// ---------------------------------------------------------------------------
// Releases
// ---------------------------------------------------------------------------

type ghRelease struct {
	ID          int64      `json:"id"`
	TagName     string     `json:"tag_name"`
	Name        string     `json:"name"`
	HTMLURL     string     `json:"html_url"`
	Draft       bool       `json:"draft"`
	Author      *ghUser    `json:"author"`
	PublishedAt *time.Time `json:"published_at"`
}

type releaseState struct {
	Tag         string `json:"tag"`
	SHA         string `json:"sha,omitempty"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Actor       string `json:"actor,omitempty"`
	PublishedAt int64  `json:"published_at"`
	// HistoryUntil marks run results up to this time as backfill.
	HistoryUntil int64  `json:"history_until,omitempty"`
	Failed       string `json:"failed,omitempty"` // last failed run reported
	ETag         string `json:"etag,omitempty"`
	ETagURL      string `json:"etag_url,omitempty"`
	Workflow     string `json:"workflow,omitempty"`
}

func (rp *repoPoll) pollReleases(ctx context.Context) error {
	releases, res, err := list(ctx, rp, rp.path+"/releases", url.Values{"per_page": {strconv.Itoa(releasesPerPage)}}, 1, decodeArray[ghRelease], func(*ghRelease) bool { return true })
	if err != nil {
		return err
	}
	releases = slices.DeleteFunc(releases, func(r ghRelease) bool { return r.Draft || r.PublishedAt == nil })
	sort.SliceStable(releases, func(i, j int) bool { return releases[i].PublishedAt.After(*releases[j].PublishedAt) })
	if rp.first && len(releases) > backfillReleases {
		releases = releases[:backfillReleases]
	}
	floor := rp.floor()
	for _, r := range slices.Backward(releases) {
		key := itoa(r.ID)
		published := r.PublishedAt.Unix()
		if !rp.first && published < floor {
			continue
		}
		known, err := rp.loadItem(ctx, itemRelease, key, &releaseState{})
		if err != nil {
			return err
		}
		if known {
			continue
		}
		sha, err := rp.resolveTag(ctx, r.TagName)
		if err != nil && !isDenied(err) {
			return err
		}
		title := r.Name
		if title == "" {
			title = r.TagName
		}
		st := &releaseState{
			Tag: r.TagName, SHA: sha, Title: cleanText(title, maxPollTitleLen), URL: r.HTMLURL,
			Actor: login(r.Author), PublishedAt: published,
		}
		if rp.first {
			st.HistoryUntil = res.date
		}
		rp.emit(domain.UpstreamEvent{
			ID: "github:release:" + key + ":published", Type: "release", Action: "published",
			OccurredAt: *r.PublishedAt, Backfill: rp.first, Actor: st.Actor, URL: st.URL, Title: st.Title,
			CommitSHA: st.SHA, Tag: st.Tag,
		})
		if err := rp.saveItem(itemRelease, key, true, st); err != nil {
			return err
		}
	}
	rp.done(res.date)
	return nil
}

// pollReleaseRuns watches the release workflow of recent releases.
func (rp *repoPoll) pollReleaseRuns(ctx context.Context) error {
	items, err := rp.p.store.ListActiveUpstreamItems(ctx, rp.repo.ID, itemRelease)
	if err != nil {
		return err
	}
	rp.batch.partial = true
	for _, it := range items {
		st := &releaseState{}
		if err := json.Unmarshal([]byte(it.Data), st); err != nil {
			return fmt.Errorf("decode release %s: %w", it.Key, err)
		}
		before := *st
		done, err := rp.releaseRun(ctx, it.Key, st)
		if err != nil {
			return err
		}
		active := !done && rp.p.now().Sub(fromUnix(st.PublishedAt)) < releaseWindow
		if !active || *st != before {
			if err := rp.saveItem(itemRelease, it.Key, active, st); err != nil {
				return err
			}
		}
	}
	rp.done(rp.p.now().Unix())
	return nil
}

// releaseRun reports the result of the release workflow's run for a release.
// It is done once the release is ready, or at once for a release whose tag the
// release workflow does not make (see publicTag): those only get published.
func (rp *repoPoll) releaseRun(ctx context.Context, key string, st *releaseState) (done bool, err error) {
	if !rp.publicTag(st.Tag) {
		return true, nil
	}
	if st.SHA == "" {
		st.SHA, err = rp.resolveTag(ctx, st.Tag)
		if isMissing(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	q := url.Values{"head_sha": {st.SHA}, "per_page": {strconv.Itoa(githubPerPage)}, "exclude_pull_requests": {"true"}}
	etagURL := q.Encode()
	if st.ETagURL != etagURL || st.Workflow != rp.repo.UpstreamReleaseWorkflow {
		st.ETag = ""
	}
	var raw json.RawMessage
	resp, err := rp.get(ctx, rp.path+"/actions/runs", q, st.ETag, &raw)
	if err != nil {
		return false, err
	}
	if resp.NotModified {
		return false, nil
	}
	st.ETag, st.ETagURL, st.Workflow = resp.ETag, etagURL, rp.repo.UpstreamReleaseWorkflow
	runs, err := decodeRuns(raw)
	if err != nil {
		return false, fmt.Errorf("decode release runs: %w", err)
	}

	// The newest run for this tag that was not skipped decides. A run for
	// another tag on the same commit is reported by run under that tag.
	var run *ghRun
	for i := range runs {
		r := &runs[i]
		if r.HeadSHA != st.SHA || !rp.isRelease(r) || r.Conclusion == "skipped" {
			continue
		}
		if tag, err := rp.tagOf(ctx, r); err != nil {
			return false, err
		} else if tag != st.Tag {
			continue
		}
		if run == nil || r.CreatedAt.After(run.CreatedAt) || r.CreatedAt.Equal(run.CreatedAt) && r.ID > run.ID {
			run = r
		}
	}
	if run == nil {
		return rp.sharedReady(ctx, key, st, runs)
	}
	if !run.finished() {
		return false, nil
	}
	history := run.UpdatedAt.Unix() <= st.HistoryUntil
	attempt := max(run.RunAttempt, 1)
	switch {
	case run.Conclusion == "success":
		rp.emit(domain.UpstreamEvent{
			ID: "github:release:" + key + ":ready", Type: "release", Action: "ready",
			OccurredAt: fromUnix(max(run.UpdatedAt.Unix(), st.PublishedAt)), Backfill: history, Actor: st.Actor,
			URL: st.URL, Title: st.Title, CommitSHA: st.SHA, Tag: st.Tag, RunID: run.ID, RunAttempt: attempt,
		})
		return true, nil
	case failedConclusion(run.Conclusion):
		// Usually recorded already with the run itself; the shared event ID
		// keeps it from appearing twice.
		if id := fmt.Sprintf("%d:%d", run.ID, attempt); st.Failed != id {
			st.Failed = id
			rp.releaseFailed(run, st.Tag, history)
		}
	}
	return false, nil
}

// sharedReady reports a release as ready when its commit has several public
// tags and the release run does not say which of them it built (one workflow
// makes v*, another witness-v*). Whichever workflow made the release, it is
// complete once the release run and all runs started with it have succeeded.
// The event names no run, because the right one is not known.
func (rp *repoPoll) sharedReady(ctx context.Context, key string, st *releaseState, runs []ghRun) (done bool, err error) {
	tags, err := rp.tagsOn(ctx, st.SHA)
	if err != nil {
		return false, err
	}
	public := 0
	for _, t := range tags {
		if rp.publicTag(t) {
			public++
		}
	}
	if public < 2 || !slices.Contains(tags, st.Tag) {
		return false, nil
	}

	newer := func(a, b *ghRun) bool {
		return b == nil || a.CreatedAt.After(b.CreatedAt) || a.CreatedAt.Equal(b.CreatedAt) && a.ID > b.ID
	}
	// A run started by a tag built that tag, so it says nothing about others.
	var release *ghRun
	for i := range runs {
		r := &runs[i]
		if r.HeadSHA == st.SHA && rp.isRelease(r) && r.Conclusion != "skipped" &&
			!slices.Contains(tags, r.HeadBranch) && newer(r, release) {
			release = r
		}
	}
	if release == nil || !release.finished() || release.Conclusion != "success" {
		return false, nil
	}
	// The newest run of each workflow counts, so a new run can replace a failed one.
	newest := map[int64]*ghRun{}
	for i := range runs {
		r := &runs[i]
		if r.HeadSHA == st.SHA && r.Event == release.Event && r.HeadBranch == release.HeadBranch && newer(r, newest[r.WorkflowID]) {
			newest[r.WorkflowID] = r
		}
	}
	at := max(release.UpdatedAt.Unix(), st.PublishedAt)
	for _, r := range newest {
		if !r.finished() || r.Conclusion != "success" && r.Conclusion != "skipped" && r.Conclusion != "neutral" {
			return false, nil
		}
		at = max(at, r.UpdatedAt.Unix())
	}
	rp.emit(domain.UpstreamEvent{
		ID: "github:release:" + key + ":ready", Type: "release", Action: "ready",
		OccurredAt: fromUnix(at), Backfill: at <= st.HistoryUntil, Actor: st.Actor,
		URL: st.URL, Title: st.Title, CommitSHA: st.SHA, Tag: st.Tag,
	})
	return true, nil
}

func (rp *repoPoll) releaseFailed(r *ghRun, tag string, backfill bool) {
	attempt := max(r.RunAttempt, 1)
	rp.emit(domain.UpstreamEvent{
		ID: fmt.Sprintf("github:release_run:%d:%d:failed", r.ID, attempt), Type: "release", Action: "failed",
		OccurredAt: r.UpdatedAt, Backfill: backfill, Actor: r.actor(), URL: r.HTMLURL, Title: r.name(),
		CommitSHA: r.HeadSHA, Tag: tag, RunID: r.ID, RunAttempt: attempt,
	})
}

// resolveTag returns the commit a tag points to, following annotated tags.
// The commits endpoint rejects the tags/NAME form for those.
func (rp *repoPoll) resolveTag(ctx context.Context, tag string) (string, error) {
	parts := strings.Split(tag, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	type object struct {
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	path := rp.path + "/git/ref/tags/" + strings.Join(parts, "/")
	for range 5 {
		var o object
		if _, err := rp.get(ctx, path, nil, "", &o); err != nil {
			return "", err
		}
		if o.Object.Type != "tag" {
			return o.Object.SHA, nil
		}
		path = rp.path + "/git/tags/" + url.PathEscape(o.Object.SHA)
	}
	return "", fmt.Errorf("tag %q is nested too deeply", tag)
}

// publicTag reports whether the release workflow makes tag: it matches the
// repo's upstream_public_tags, or there are none. Other workflows release
// other tags from the same commits (Sharkfin's client/ts/v* next to v*).
func (rp *repoPoll) publicTag(tag string) bool {
	return len(rp.repo.UpstreamPublicTags) == 0 || matchesAnyGlob(rp.repo.UpstreamPublicTags, tag)
}

// tagOf finds the tag that a release run was building: the tag that started
// the run, or else the only public tag on its commit. It is empty if the run
// failed before tagging, or if several public tags leave it unclear. Both
// paths that report a failed run use it, so they agree on the tag.
func (rp *repoPoll) tagOf(ctx context.Context, r *ghRun) (string, error) {
	tags, err := rp.tagsOn(ctx, r.HeadSHA)
	if err != nil {
		return "", err
	}
	if r.HeadBranch != "" && slices.Contains(tags, r.HeadBranch) {
		return r.HeadBranch, nil
	}
	found := ""
	for _, t := range tags {
		if !rp.publicTag(t) {
			continue
		}
		if found != "" {
			return "", nil
		}
		found = t
	}
	return found, nil
}

// tagsOn lists the tags on a commit, once per poll.
func (rp *repoPoll) tagsOn(ctx context.Context, sha string) ([]string, error) {
	if tags, ok := rp.tags[sha]; ok {
		return tags, nil
	}
	tags := []string{}
	for page := 1; page <= 3; page++ {
		var list []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		q := url.Values{"per_page": {strconv.Itoa(githubPerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := rp.get(ctx, rp.path+"/tags", q, "", &list)
		if err != nil {
			if isDenied(err) {
				break
			}
			return nil, err
		}
		for _, t := range list {
			if t.Commit.SHA == sha && !slices.Contains(tags, t.Name) {
				tags = append(tags, t.Name)
			}
		}
		if !resp.HasNext {
			break
		}
	}
	rp.tags[sha] = tags
	return tags, nil
}
