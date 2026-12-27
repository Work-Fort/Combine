package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	eventsPerPage   = 100
	releasesPerPage = 30
	tagPages        = 3
)

// Events is the GitHub adapter of domain.ForgeEvents.
type Events struct {
	client *Client
	tokens TokenSource
}

var (
	_ domain.ForgeEvents      = (*Events)(nil)
	_ domain.ForgeEventReader = (*eventReader)(nil)
)

// Open implements domain.ForgeEvents.
func (e *Events) Open(ctx context.Context, repo domain.ForgeRepoRef) (domain.ForgeEventReader, error) {
	token, err := e.tokens(ctx, repo)
	if err != nil {
		return nil, err
	}
	return &eventReader{client: e.client, token: token, path: repoPath(repo)}, nil
}

// eventReader reads the repository at path, /repos/OWNER/NAME.
type eventReader struct {
	client *Client
	token  string
	path   string
}

// Slowdown implements domain.ForgeEventReader.
func (r *eventReader) Slowdown() int { return r.client.Slowdown(r.token) }

func (r *eventReader) get(ctx context.Context, path string, q url.Values, etag string, out any) (*Response, error) {
	return r.client.Get(ctx, Request{Path: r.path + path, Query: q, Token: r.token, ETag: etag}, out)
}

// listEvents fetches a newest-first listing until older returns true for an
// entry or opts.MaxPages is reached. The first page is requested
// conditionally: a newest-first listing cannot change without changing its
// first page.
func listEvents[G, T any](ctx context.Context, r *eventReader, path string, q url.Values, opts domain.ForgeEventListOptions, decode func(json.RawMessage) ([]G, error), older func(*G) bool, convert func(*G) T) (domain.ForgeEventList[T], error) {
	var res domain.ForgeEventList[T]
	if q.Get("per_page") == "" {
		q.Set("per_page", strconv.Itoa(eventsPerPage))
	}
	key := r.path + path + "?" + q.Encode()
	etag := ""
	if opts.Validator.Request == key {
		etag = opts.Validator.ETag
	}
	for page := 1; ; page++ {
		if page > 1 {
			q.Set("page", strconv.Itoa(page))
			etag = ""
		}
		var raw json.RawMessage
		resp, err := r.get(ctx, path, q, etag, &raw)
		if err != nil {
			return res, err
		}
		if page == 1 {
			res.Date = resp.Date
			if resp.NotModified {
				res.NotModified, res.Validator = true, opts.Validator
				return res, nil
			}
			res.Validator = domain.ForgeValidator{ETag: resp.ETag, Request: key}
			res.HasMore = resp.HasNext
		}
		entries, err := decode(raw)
		if err != nil {
			return res, fmt.Errorf("decode GitHub listing: %w", err)
		}
		if page == 1 {
			res.FirstPage = len(entries)
		}
		for i := range entries {
			res.Entries = append(res.Entries, convert(&entries[i]))
		}
		if !resp.HasNext || len(entries) == 0 || older != nil && older(&entries[len(entries)-1]) {
			return res, nil
		}
		if page == opts.MaxPages {
			res.Truncated = true
			return res, nil
		}
	}
}

func decodeArray[T any](raw json.RawMessage) ([]T, error) {
	var out []T
	err := json.Unmarshal(raw, &out)
	return out, err
}

type ghUser struct {
	Login string `json:"login"`
}

func login(u *ghUser) string {
	if u == nil {
		return ""
	}
	return u.Login
}

type ghRepoName struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

func fullName(r *ghRepoName) string {
	if r == nil {
		return ""
	}
	return r.FullName
}

func idOf(r *ghRepoName) string {
	if r == nil || r.ID == 0 {
		return ""
	}
	return strconv.FormatInt(r.ID, 10)
}

type ghEventIssue struct {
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

func (is *ghEventIssue) toDomain() domain.ForgeEventIssue {
	return domain.ForgeEventIssue{
		Number: is.Number, Title: is.Title, State: is.State, Reopened: is.StateReason == "reopened",
		URL: is.HTMLURL, Author: login(is.User), AuthorAssociation: is.AuthorAssociation, ClosedBy: login(is.ClosedBy),
		CreatedAt: is.CreatedAt, UpdatedAt: is.UpdatedAt, ClosedAt: is.ClosedAt, PullRequest: is.PullRequest != nil,
	}
}

// updatedFirst is the query of a listing by last update.
func updatedFirst(opts domain.ForgeEventListOptions) url.Values {
	q := url.Values{"sort": {"updated"}, "direction": {"desc"}, "state": {"all"}}
	if opts.OpenOnly {
		q.Set("state", "open")
	}
	return q
}

// ListIssues implements domain.ForgeEventReader.
func (r *eventReader) ListIssues(ctx context.Context, opts domain.ForgeEventListOptions) (domain.ForgeEventList[domain.ForgeEventIssue], error) {
	q := updatedFirst(opts)
	if !opts.Since.IsZero() {
		q.Set("since", opts.Since.UTC().Format(time.RFC3339))
	}
	return listEvents(ctx, r, "/issues", q, opts, decodeArray[ghEventIssue], nil, (*ghEventIssue).toDomain)
}

// IssueClosedBy implements domain.ForgeEventReader.
func (r *eventReader) IssueClosedBy(ctx context.Context, number int64) (string, error) {
	var is ghEventIssue
	_, err := r.get(ctx, "/issues/"+strconv.FormatInt(number, 10), nil, "", &is)
	return login(is.ClosedBy), err
}

type ghEventRef struct {
	Ref  string      `json:"ref"`
	SHA  string      `json:"sha"`
	Repo *ghRepoName `json:"repo"`
}

type ghEventPull struct {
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
	Head              ghEventRef `json:"head"`
	Base              ghEventRef `json:"base"`
}

func (pr *ghEventPull) toDomain() domain.ForgeEventPR {
	return domain.ForgeEventPR{
		Number: pr.Number, Title: pr.Title, State: pr.State, URL: pr.HTMLURL,
		Author: login(pr.User), AuthorAssociation: pr.AuthorAssociation,
		SourceBranch: pr.Head.Ref, HeadSHA: pr.Head.SHA, HeadRepo: fullName(pr.Head.Repo), HeadRepoID: idOf(pr.Head.Repo),
		TargetBranch: pr.Base.Ref, BaseRepo: fullName(pr.Base.Repo), BaseRepoID: idOf(pr.Base.Repo), MergeSHA: pr.MergeCommitSHA, MergedBy: login(pr.MergedBy),
		CreatedAt: pr.CreatedAt, UpdatedAt: pr.UpdatedAt, ClosedAt: pr.ClosedAt, MergedAt: pr.MergedAt,
	}
}

// ListPullRequests implements domain.ForgeEventReader. The endpoint has no
// since parameter, so the listing ends after the page that goes past it.
func (r *eventReader) ListPullRequests(ctx context.Context, opts domain.ForgeEventListOptions) (domain.ForgeEventList[domain.ForgeEventPR], error) {
	older := func(pr *ghEventPull) bool { return pr.UpdatedAt.Unix() < opts.Since.Unix() }
	return listEvents(ctx, r, "/pulls", updatedFirst(opts), opts, decodeArray[ghEventPull], older, (*ghEventPull).toDomain)
}

// GetPullRequest implements domain.ForgeEventReader.
func (r *eventReader) GetPullRequest(ctx context.Context, number int64, v domain.ForgeValidator) (domain.ForgeEventList[domain.ForgeEventPR], error) {
	one := func(raw json.RawMessage) ([]ghEventPull, error) {
		pr := make([]ghEventPull, 1)
		return pr, json.Unmarshal(raw, &pr[0])
	}
	opts := domain.ForgeEventListOptions{MaxPages: 1, Validator: v}
	return listEvents(ctx, r, "/pulls/"+strconv.FormatInt(number, 10), url.Values{}, opts, one, nil, (*ghEventPull).toDomain)
}

// PullRequestMerge implements domain.ForgeEventReader.
func (r *eventReader) PullRequestMerge(ctx context.Context, number int64) (mergedBy, sha string, err error) {
	var pr ghEventPull
	_, err = r.get(ctx, "/pulls/"+strconv.FormatInt(number, 10), nil, "", &pr)
	return login(pr.MergedBy), pr.MergeCommitSHA, err
}

var reviewResults = map[string]string{
	"APPROVED":          "approved",
	"CHANGES_REQUESTED": "changes_requested",
	"COMMENTED":         "commented",
}

// ListReviews implements domain.ForgeEventReader.
func (r *eventReader) ListReviews(ctx context.Context, number int64, maxPages int) ([]domain.ForgeEventReview, time.Time, error) {
	var date time.Time
	var reviews []domain.ForgeEventReview
	for page := 1; page <= maxPages; page++ {
		var entries []struct {
			ID                int64      `json:"id"`
			User              *ghUser    `json:"user"`
			State             string     `json:"state"`
			HTMLURL           string     `json:"html_url"`
			AuthorAssociation string     `json:"author_association"`
			SubmittedAt       *time.Time `json:"submitted_at"`
			CommitID          string     `json:"commit_id"`
		}
		q := url.Values{"per_page": {strconv.Itoa(eventsPerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := r.get(ctx, "/pulls/"+strconv.FormatInt(number, 10)+"/reviews", q, "", &entries)
		if err != nil {
			return nil, date, err
		}
		if page == 1 {
			date = resp.Date
		}
		for _, e := range entries {
			reviews = append(reviews, domain.ForgeEventReview{
				ID: e.ID, Result: reviewResults[e.State], URL: e.HTMLURL, Author: login(e.User),
				AuthorAssociation: e.AuthorAssociation, CommitSHA: e.CommitID, SubmittedAt: e.SubmittedAt,
			})
		}
		if !resp.HasNext {
			break
		}
	}
	return reviews, date, nil
}

type ghEventRun struct {
	ID              int64       `json:"id"`
	WorkflowID      int64       `json:"workflow_id"`
	Name            string      `json:"name"`
	Path            string      `json:"path"`
	Event           string      `json:"event"`
	Status          string      `json:"status"`
	Conclusion      string      `json:"conclusion"`
	RunAttempt      int64       `json:"run_attempt"`
	HTMLURL         string      `json:"html_url"`
	HeadBranch      string      `json:"head_branch"`
	HeadSHA         string      `json:"head_sha"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
	RunStartedAt    time.Time   `json:"run_started_at"`
	Actor           *ghUser     `json:"actor"`
	TriggeringActor *ghUser     `json:"triggering_actor"`
	HeadRepository  *ghRepoName `json:"head_repository"`
	Repository      *ghRepoName `json:"repository"`
}

func (r *ghEventRun) toDomain() domain.ForgeEventRun {
	// Runs awaiting approval are not finished: GitHub reports those as
	// completed with conclusion action_required, then runs the same attempt.
	finished := r.Status == "completed" && r.Conclusion != "action_required"
	file, _, _ := strings.Cut(r.Path, "@")
	run := domain.ForgeEventRun{
		ID: r.ID, Attempt: max(r.RunAttempt, 1),
		Title: r.Name, WorkflowID: r.WorkflowID, WorkflowName: r.Name, WorkflowFile: file,
		Trigger: r.Event, ForPullRequest: strings.HasPrefix(r.Event, "pull_request"),
		Started:  finished && r.Conclusion != "skipped" || r.Status == "in_progress",
		Finished: finished, Conclusion: r.Conclusion,
		URL: r.HTMLURL, Actor: login(r.TriggeringActor), Branch: r.HeadBranch, SHA: r.HeadSHA,
		HeadRepo: fullName(r.HeadRepository), Repo: fullName(r.Repository),
		HeadRepoID: idOf(r.HeadRepository), RepoID: idOf(r.Repository),
		CreatedAt: r.CreatedAt, StartedAt: r.RunStartedAt, UpdatedAt: r.UpdatedAt,
	}
	if run.Title == "" {
		run.Title = r.Path
	}
	if run.Actor == "" {
		run.Actor = login(r.Actor)
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = r.CreatedAt
	}
	return run
}

func decodeRuns(raw json.RawMessage) ([]ghEventRun, error) {
	var out struct {
		WorkflowRuns []ghEventRun `json:"workflow_runs"`
	}
	err := json.Unmarshal(raw, &out)
	return out.WorkflowRuns, err
}

// ListRuns implements domain.ForgeEventReader.
func (r *eventReader) ListRuns(ctx context.Context, opts domain.ForgeEventListOptions) (domain.ForgeEventList[domain.ForgeEventRun], error) {
	older := func(run *ghEventRun) bool { return run.CreatedAt.Unix() < opts.Since.Unix() }
	return listEvents(ctx, r, "/actions/runs", url.Values{"exclude_pull_requests": {"true"}}, opts, decodeRuns, older, (*ghEventRun).toDomain)
}

// ListCommitRuns implements domain.ForgeEventReader.
func (r *eventReader) ListCommitRuns(ctx context.Context, sha string, v domain.ForgeValidator) (domain.ForgeEventList[domain.ForgeEventRun], error) {
	var res domain.ForgeEventList[domain.ForgeEventRun]
	q := url.Values{"head_sha": {sha}, "per_page": {strconv.Itoa(eventsPerPage)}, "exclude_pull_requests": {"true"}}
	// Stored validators name the query only.
	key := q.Encode()
	etag := ""
	if v.Request == key {
		etag = v.ETag
	}
	var raw json.RawMessage
	resp, err := r.get(ctx, "/actions/runs", q, etag, &raw)
	if err != nil {
		return res, err
	}
	res.Date = resp.Date
	if resp.NotModified {
		res.NotModified, res.Validator = true, v
		return res, nil
	}
	res.Validator = domain.ForgeValidator{ETag: resp.ETag, Request: key}
	runs, err := decodeRuns(raw)
	if err != nil {
		return res, fmt.Errorf("decode release runs: %w", err)
	}
	for i := range runs {
		res.Entries = append(res.Entries, runs[i].toDomain())
	}
	res.FirstPage, res.HasMore, res.Truncated = len(runs), resp.HasNext, resp.HasNext
	return res, nil
}

// GetRun implements domain.ForgeEventReader.
func (r *eventReader) GetRun(ctx context.Context, id int64) (*domain.ForgeEventRun, error) {
	var run ghEventRun
	if _, err := r.get(ctx, "/actions/runs/"+strconv.FormatInt(id, 10), url.Values{"exclude_pull_requests": {"true"}}, "", &run); err != nil {
		return nil, err
	}
	out := run.toDomain()
	return &out, nil
}

type ghEventRelease struct {
	ID          int64      `json:"id"`
	TagName     string     `json:"tag_name"`
	Name        string     `json:"name"`
	HTMLURL     string     `json:"html_url"`
	Draft       bool       `json:"draft"`
	Author      *ghUser    `json:"author"`
	PublishedAt *time.Time `json:"published_at"`
}

func decodeReleases(raw json.RawMessage) ([]ghEventRelease, error) {
	releases, err := decodeArray[ghEventRelease](raw)
	return slices.DeleteFunc(releases, func(r ghEventRelease) bool { return r.Draft || r.PublishedAt == nil }), err
}

// ListReleases implements domain.ForgeEventReader. It reads one page.
func (r *eventReader) ListReleases(ctx context.Context, v domain.ForgeValidator) (domain.ForgeEventList[domain.ForgeEventRelease], error) {
	q := url.Values{"per_page": {strconv.Itoa(releasesPerPage)}}
	return listEvents(ctx, r, "/releases", q, domain.ForgeEventListOptions{MaxPages: 1, Validator: v}, decodeReleases, nil,
		func(rel *ghEventRelease) domain.ForgeEventRelease {
			return domain.ForgeEventRelease{
				ID: rel.ID, Tag: rel.TagName, Name: rel.Name, URL: rel.HTMLURL, Author: login(rel.Author), PublishedAt: *rel.PublishedAt,
			}
		})
}

// TagCommit implements domain.ForgeEventReader, following annotated tags. The
// commits endpoint rejects the tags/NAME form for those.
func (r *eventReader) TagCommit(ctx context.Context, tag string) (string, error) {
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
	path := "/git/ref/tags/" + strings.Join(parts, "/")
	for range 5 {
		var o object
		if _, err := r.get(ctx, path, nil, "", &o); err != nil {
			return "", err
		}
		if o.Object.Type != "tag" {
			return o.Object.SHA, nil
		}
		path = "/git/tags/" + url.PathEscape(o.Object.SHA)
	}
	return "", fmt.Errorf("tag %q is nested too deeply", tag)
}

// CommitTags implements domain.ForgeEventReader. It looks at the first pages
// of the repository's tags.
func (r *eventReader) CommitTags(ctx context.Context, sha string) ([]string, error) {
	tags := []string{}
	for page := 1; page <= tagPages; page++ {
		var list []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		q := url.Values{"per_page": {strconv.Itoa(eventsPerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := r.get(ctx, "/tags", q, "", &list)
		if err != nil {
			return tags, err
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
	return tags, nil
}
