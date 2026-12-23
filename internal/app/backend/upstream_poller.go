package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/github"
)

const (
	pollerTick         = 5 * time.Second
	pollerConcurrency  = 4
	pollRepoTimeout    = 5 * time.Minute
	pollCommitTimeout  = 15 * time.Second
	pruneInterval      = time.Hour
	deniedRetry        = 10 * time.Minute
	pollOverlap        = 5 * time.Minute
	maxPollTitleLen    = 256
	maxPollNameLen     = 255
	maxPollURLLen      = 1024
	maxPollErrorLen    = 300
	githubPerPage      = 100
	githubAPIHost      = "api.github.com"
	eventSourceGitHub  = "github"
	pollStatusOK       = "ok"
	pollStatusError    = "error"
	pollStatusLimited  = "rate_limited"
	pollStatusDenied   = "forbidden"
	pollStatusNotFound = "not_found"
	pollStatusUnauth   = "unauthorized"
)

var upstreamEventPollsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "combine",
	Subsystem: "upstream",
	Name:      "event_polls_total",
	Help:      "Total upstream event polls by source and status",
}, []string{"source", "status"})

// UpstreamPoller polls GitHub for repositories with upstream_events enabled
// and records what happened in their event feeds.
type UpstreamPoller struct {
	be     *Backend
	store  domain.Store
	client *github.Client
	apiURL string
	logger *log.Logger
	now    func() time.Time
	// jitter returns a number in [0, 1).
	jitter func() float64
	tick   time.Duration
	wake   chan struct{}
	// sync syncs an auto-mode repository after a poll recorded a release.
	sync func(ctx context.Context, name string)
	// health tracks the last successful poll of each repository.
	health *pollHealth
}

// NewUpstreamPoller validates the API configuration and returns a poller.
func (d *Backend) NewUpstreamPoller() (*UpstreamPoller, error) {
	cfg := github.Config{BaseURL: d.cfg.UpstreamGitHubAPIURL}
	if cfg.BaseURL == "" {
		cfg.BaseURL = github.DefaultBaseURL
	}
	if err := d.checkGitHubAPIHost(cfg.BaseURL); err != nil {
		return nil, err
	}
	cfg.Transport = &apiTransport{network: d.network, allowPrivate: d.cfg.UpstreamAllowPrivate}
	p := &UpstreamPoller{
		be:     d,
		apiURL: cfg.BaseURL,
		store:  d.store,
		logger: d.logger.WithPrefix("upstream-events"),
		now:    time.Now,
		jitter: rand.Float64,
		tick:   pollerTick,
		wake:   make(chan struct{}, 1),
		health: newPollHealth(),
		sync: func(ctx context.Context, name string) {
			d.AutoSyncUpstream(ctx, name, AutoSyncRelease)
		},
	}
	cfg.Now = func() time.Time { return p.now() }
	client, err := github.New(cfg)
	if err != nil {
		return nil, err
	}
	p.client = client
	return p, nil
}

// checkGitHubAPIHost ensures tokens only go to an allowlisted host. GitHub's
// own API host is implied by github.com; any other must be listed itself.
func (d *Backend) checkGitHubAPIHost(baseURL string) error {
	u, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("%w: invalid GitHub API URL", ErrUpstreamValidation)
	}
	host := strings.ToLower(u.Hostname())
	if hostInList(host, d.cfg.UpstreamAllowedHosts) {
		return nil
	}
	if host == githubAPIHost && (len(d.cfg.UpstreamAllowedHosts) == 0 || hostInList(githubHost, d.cfg.UpstreamAllowedHosts)) {
		return nil
	}
	return fmt.Errorf("%w: GitHub API host %q is not in allowed_hosts", ErrUpstreamValidation, host)
}

// pollSchedule is when one repository is polled next.
type pollSchedule struct {
	running   bool
	last      time.Time
	notBefore time.Time
	factor    int
	jitter    float64
}

func (s *pollSchedule) due(now time.Time, interval time.Duration) bool {
	if s.running || now.Before(s.notBefore) {
		return false
	}
	if s.last.IsZero() {
		return true
	}
	// Vary each cycle by ±10% so repositories drift apart.
	wait := time.Duration(float64(interval) * float64(s.factor) * (0.9 + 0.2*s.jitter))
	return !now.Before(s.last.Add(wait))
}

// Wake makes Run look at the settings now instead of at its next tick.
func (p *UpstreamPoller) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run polls until ctx is canceled, then waits for running polls to stop.
func (p *UpstreamPoller) Run(ctx context.Context) {
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		schedules = make(map[int64]*pollSchedule)
		slots     = make(chan struct{}, pollerConcurrency)
		lastPrune = p.now() // prune only after repos had a chance to catch up
		lastErr   string
	)
	defer wg.Wait()

	ticker := time.NewTicker(p.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-p.wake:
		}

		settings, err := p.be.UpstreamEventSettings(ctx)
		if err != nil {
			if ctx.Err() == nil && err.Error() != lastErr {
				p.logger.Error("upstream event settings unusable, polling paused", "err", err)
				lastErr = err.Error()
			}
			continue
		}
		lastErr = ""

		now := p.now()
		if settings.RetentionDays > 0 && now.Sub(lastPrune) >= pruneInterval {
			lastPrune = now
			if _, err := p.store.PruneUpstreamEvents(ctx, retentionHorizon(now, settings.RetentionDays)); err != nil && ctx.Err() == nil {
				p.logger.Error("failed to prune upstream events", "err", err)
			}
		}
		if settings.PollInterval == 0 {
			p.health.track(now, 0, nil)
			continue
		}

		repos, err := p.store.ListRepos(ctx)
		if err != nil {
			if ctx.Err() == nil {
				p.logger.Error("failed to list repositories", "err", err)
			}
			continue
		}

		// Before any poll starts, so its outcome finds the repository.
		tracked := make(map[int64]string)
		for _, repo := range repos {
			if repo.UpstreamEvents {
				tracked[repo.ID] = repo.Name
			}
		}
		p.health.track(now, settings.PollInterval, tracked)

		mu.Lock()
		for _, repo := range repos {
			if !repo.UpstreamEvents {
				continue
			}
			s := schedules[repo.ID]
			if s == nil {
				spread := min(settings.PollInterval, 5*time.Minute)
				s = &pollSchedule{factor: 1, notBefore: now.Add(time.Duration(p.jitter() * float64(spread)))}
				schedules[repo.ID] = s
			}
			if !s.due(now, settings.PollInterval) {
				continue
			}
			select {
			case slots <- struct{}{}:
			default:
				continue // all workers busy; still due on the next tick
			}
			s.running, s.last, s.jitter = true, now, p.jitter()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				factor, pausedUntil := p.pollOnce(ctx, repo, settings.RetentionDays)
				mu.Lock()
				defer mu.Unlock()
				s.running, s.factor, s.notBefore = false, factor, pausedUntil
			}()
		}
		for id, s := range schedules {
			if _, ok := tracked[id]; !ok && !s.running {
				delete(schedules, id)
			}
		}
		mu.Unlock()
	}
}

// pollOnce polls one repo and returns how its next poll must slow down.
func (p *UpstreamPoller) pollOnce(ctx context.Context, repo *domain.Repo, retentionDays int) (factor int, pausedUntil time.Time) {
	defer func() {
		if r := recover(); r != nil {
			p.logger.Error("panic while polling upstream events", "repo", repo.Name, "panic", r)
			upstreamPollErrorsTotal.WithLabelValues(pollErrorPanic).Inc()
			factor = 10
		}
	}()
	pollCtx, cancel := context.WithTimeout(ctx, pollRepoTimeout)
	defer cancel()

	rp, token, err := p.pollRepoAndFollowUp(pollCtx, repo, retentionDays)
	if err == nil && rp != nil && !rp.failed && ctx.Err() == nil {
		p.health.success(repo.ID, p.now())
	}
	var limited *github.RateLimitError
	switch {
	case err == nil || ctx.Err() != nil || errors.Is(err, domain.ErrUpstreamFeedChanged):
	case errors.As(err, &limited):
		pausedUntil = limited.Until
	default:
		p.logger.Error("failed to poll upstream events", "repo", repo.Name, "err", err)
	}
	return p.client.Slowdown(token), pausedUntil
}

func retentionHorizon(now time.Time, days int) time.Time {
	if days <= 0 {
		return time.Time{}
	}
	return now.AddDate(0, 0, -days)
}

// sourceState is the persisted cursor of one source. Times are Unix seconds on
// GitHub's clock.
type sourceState struct {
	// Baseline is when the source was first polled successfully. Anything
	// older is history, recorded only by that first poll.
	Baseline int64 `json:"baseline,omitempty"`
	// SeenThrough is the time of the last successful poll.
	SeenThrough int64 `json:"seen_through,omitempty"`
	// Cursor is the newest updated_at seen. It only moves when something
	// changed, which keeps the request URL, and so its ETag, stable.
	Cursor  int64  `json:"cursor,omitempty"`
	ETag    string `json:"etag,omitempty"`
	ETagURL string `json:"etag_url,omitempty"`
	// PageFloor is the created_at of the oldest entry on the first page, when
	// more pages exist. A 304 says nothing about entries older than it.
	PageFloor int64 `json:"page_floor,omitempty"`
	// Incomplete means the first poll could not list every open object.
	Incomplete bool `json:"incomplete,omitempty"`
}

// pollBatch collects what one source's poll produced.
type pollBatch struct {
	events []*domain.UpstreamEvent
	items  map[string]*domain.UpstreamItem
	// partial means events and items are valid even if the poll then failed.
	partial bool
}

// repoPoll is one poll of one repository.
type repoPoll struct {
	p       *UpstreamPoller
	repo    *domain.Repo
	path    string // /repos/OWNER/NAME
	full    string // OWNER/NAME
	token   string
	feed    *domain.UpstreamFeed
	horizon int64
	first   bool
	st      *sourceState
	batch   *pollBatch
	tags    map[string][]string // commit -> tags on it, looked up in this poll
	// released means this poll recorded a new, non-backfill release.
	released bool
	// merged are the upstream pull requests this poll saw being merged,
	// outside the backfill.
	merged []UpstreamMergedPR
	// failed means a source failed or was skipped after a lasting refusal.
	failed bool
}

type pollSource struct {
	name string
	poll func(*repoPoll, context.Context) error
}

// pollSources run in order: later ones use items stored by earlier ones.
var pollSources = []pollSource{
	{"issues", (*repoPoll).pollIssues},
	{"pull_requests", (*repoPoll).pollPullRequests},
	{"reviews", (*repoPoll).pollReviews},
	{"workflow_runs", (*repoPoll).pollWorkflowRuns},
	{"releases", (*repoPoll).pollReleases},
	{"release_runs", (*repoPoll).pollReleaseRuns},
}

// PollRepo polls every source of one repository once. Failures of a source are
// recorded in its poll status and do not stop the others, except rate limits,
// which are returned. It also returns the token used.
//
// Local pull requests of upstream pull requests the poll saw being merged are
// marked merged when their source branch is still at the merged head.
//
// If the poll recorded a new release and the repository's sync mode is auto,
// the repository is synced from its upstream right after the poll.
func (p *UpstreamPoller) PollRepo(ctx context.Context, repo *domain.Repo, retentionDays int) (string, error) {
	_, token, err := p.pollRepoAndFollowUp(ctx, repo, retentionDays)
	return token, err
}

// pollRepoAndFollowUp is PollRepo, also returning the poll for its outcome.
func (p *UpstreamPoller) pollRepoAndFollowUp(ctx context.Context, repo *domain.Repo, retentionDays int) (*repoPoll, string, error) {
	rp, token, err := p.pollRepo(ctx, repo, retentionDays)
	// Before any sync, so local pull requests keep the base branch as it was
	// before the merge.
	if rp != nil && ctx.Err() == nil {
		for _, m := range rp.merged {
			p.be.ReconcileMergedPullRequestsByUpstreamPR(ctx, repo, m, nil)
		}
	}
	if rp != nil && rp.released && repo.UpstreamSyncMode == domain.UpstreamSyncAuto && ctx.Err() == nil {
		p.sync(ctx, repo.Name)
	}
	return rp, token, err
}

func (p *UpstreamPoller) pollRepo(ctx context.Context, repo *domain.Repo, retentionDays int) (*repoPoll, string, error) {
	owner, name, ok := githubRepo(repo.UpstreamURL)
	if !repo.UpstreamEvents || !ok {
		return nil, "", nil
	}
	feed, err := p.store.EnsureUpstreamFeed(ctx, repo.ID)
	if err != nil {
		return nil, "", err
	}
	stored, err := p.store.ListUpstreamPollStates(ctx, repo.ID)
	if err != nil {
		return nil, "", err
	}
	states := make(map[string]*domain.UpstreamPollState, len(stored))
	for _, s := range stored {
		states[s.Source] = s
	}

	// Canonical form, so ssh URLs find their owner's token too.
	canonical := "https://" + githubHost + "/" + owner + "/" + name
	net, setupErr := p.be.network.Snapshot(ctx)
	if setupErr != nil {
		// The cause may name a file path, which belongs in the log only.
		p.logger.Error("network settings unavailable", "repo", repo.Name, "err", setupErr)
		setupErr = errors.New("network settings are not readable")
	} else {
		_, _, setupErr = ValidateUpstreamURL(ctx, canonical, p.be.cfg.UpstreamAllowedHosts, p.be.cfg.UpstreamAllowPrivate, net.Proxied(p.apiURL))
	}
	var token string
	if setupErr == nil {
		if token, err = p.be.readUpstreamToken(ctx, canonical); err != nil {
			// The cause names a file path, which belongs in the log only.
			p.logger.Debug("upstream token unavailable", "repo", repo.Name, "err", err)
			setupErr = errors.New("upstream token is not readable")
		}
	}

	rp := &repoPoll{
		p: p, repo: repo, token: token, feed: feed,
		path: "/repos/" + owner + "/" + name,
		full: owner + "/" + name,
		tags: make(map[string][]string),
	}
	if h := retentionHorizon(p.now(), retentionDays); !h.IsZero() {
		rp.horizon = h.Unix()
	}

	for _, src := range pollSources {
		if err := ctx.Err(); err != nil {
			return rp, token, err
		}
		prev := states[src.name]
		if prev == nil {
			prev = &domain.UpstreamPollState{Source: src.name, State: "{}"}
		}
		if setupErr == nil && deniedStatus(prev.Status) && p.now().Sub(prev.LastPollAt) < deniedRetry {
			rp.failed = true
			continue
		}
		if err := rp.pollSource(ctx, src, prev, setupErr); err != nil {
			return rp, token, err
		}
	}
	return rp, token, nil
}

// isNewRelease reports whether e announces a release that was not history
// when its source was first polled.
func isNewRelease(e *domain.UpstreamEvent) bool {
	return e.Type == "release" && (e.Action == "published" || e.Action == "ready") && !e.Backfill
}

func deniedStatus(s string) bool {
	return s == pollStatusDenied || s == pollStatusNotFound || s == pollStatusUnauth
}

// pollSource polls one source and commits the outcome.
func (rp *repoPoll) pollSource(ctx context.Context, src pollSource, prev *domain.UpstreamPollState, pollErr error) error {
	rp.st = &sourceState{}
	if err := json.Unmarshal([]byte(prev.State), rp.st); err != nil {
		return fmt.Errorf("decode %s poll state: %w", src.name, err)
	}
	rp.first = rp.st.Baseline == 0
	rp.batch = &pollBatch{items: make(map[string]*domain.UpstreamItem)}
	if pollErr == nil {
		pollErr = src.poll(rp, ctx)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	now := rp.p.now()
	next := &domain.UpstreamPollState{Source: src.name, State: prev.State, LastPollAt: now, LastSuccessAt: prev.LastSuccessAt}
	commit := &domain.UpstreamPollCommit{Feed: rp.feed, State: next, RecordedAt: now}
	if pollErr == nil || rp.batch.partial {
		commit.Events = rp.batch.events
		sort.SliceStable(commit.Events, func(i, j int) bool {
			return commit.Events[i].OccurredAt.Before(commit.Events[j].OccurredAt)
		})
		for _, it := range rp.batch.items {
			commit.Items = append(commit.Items, it)
		}
	}
	if pollErr == nil {
		data, err := json.Marshal(rp.st)
		if err != nil {
			return err
		}
		next.State, next.Status, next.LastSuccessAt = string(data), pollStatusOK, now
	} else {
		next.Status = classifyPollError(pollErr)
		next.Error = cleanText(pollErr.Error(), maxPollErrorLen)
		rp.failed = true
		upstreamPollErrorsTotal.WithLabelValues(next.Status).Inc()
	}
	upstreamEventPollsTotal.WithLabelValues(src.name, next.Status).Inc()

	// Log transitions only: the state is persisted, so a lasting failure is
	// reported once, even across restarts.
	if next.Status != prev.Status {
		switch {
		case pollErr != nil:
			rp.p.logger.Warn("upstream event source failed", "repo", rp.repo.Name, "source", src.name, "status", next.Status, "err", next.Error)
		case prev.Status != "":
			rp.p.logger.Info("upstream event source recovered", "repo", rp.repo.Name, "source", src.name)
		}
	}

	// Finish the write even if shutdown begins now; it is short and bounded.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pollCommitTimeout)
	defer cancel()
	if err := rp.p.store.CommitUpstreamPoll(commitCtx, commit); err != nil {
		return err
	}
	for _, e := range commit.Events {
		if e.Seq > 0 && isNewRelease(e) {
			rp.released = true
		}
	}
	rp.refreshCIStates(commit.Events)
	var limited *github.RateLimitError
	if errors.As(pollErr, &limited) {
		return limited
	}
	return nil
}

// refreshCIStates updates the CI state of the commits whose workflow runs
// changed. The state is read again, as it also covers checks other than runs.
func (rp *repoPoll) refreshCIStates(events []*domain.UpstreamEvent) {
	seen := make(map[string]bool)
	for _, e := range events {
		if e.Seq == 0 || e.Backfill || e.Type != "workflow_run" && e.Type != "ci" || seen[e.CommitSHA] || !commitSHA.MatchString(e.CommitSHA) {
			continue
		}
		seen[e.CommitSHA] = true
		rp.p.be.refreshForgeCIState(ForgeCIStateKey{Repo: rp.repo.Name, SHA: e.CommitSHA}, true)
	}
}

func classifyPollError(err error) string {
	var limited *github.RateLimitError
	if errors.As(err, &limited) {
		return pollStatusLimited
	}
	var status *github.StatusError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusUnauthorized:
			return pollStatusUnauth
		case http.StatusForbidden:
			return pollStatusDenied
		case http.StatusNotFound, http.StatusGone:
			return pollStatusNotFound
		}
	}
	return pollStatusError
}

// isMissing reports whether GitHub said the object does not exist.
func isMissing(err error) bool {
	var status *github.StatusError
	return errors.As(err, &status) &&
		(status.Status == http.StatusNotFound || status.Status == http.StatusGone || status.Status == http.StatusUnprocessableEntity)
}

// isDenied reports whether err is a lasting refusal rather than a hiccup.
func isDenied(err error) bool {
	return isMissing(err) || deniedStatus(classifyPollError(err))
}

func (rp *repoPoll) get(ctx context.Context, path string, q url.Values, etag string, out any) (*github.Response, error) {
	return rp.p.client.Get(ctx, github.Request{Path: path, Query: q, Token: rp.token, ETag: etag}, out)
}

// listResult describes a paged listing.
type listResult struct {
	notModified bool
	truncated   bool
	date        int64
	hasMore     bool // the first page was not the last
	firstPage   int  // number of entries on the first page
}

// list fetches a newest-first listing until stop returns true for an entry or
// maxPages is reached. The first page is requested conditionally: a newest
// first listing cannot change without changing its first page.
func list[T any](ctx context.Context, rp *repoPoll, path string, q url.Values, maxPages int, decode func(json.RawMessage) ([]T, error), stop func(*T) bool) ([]T, listResult, error) {
	var res listResult
	var all []T
	if q.Get("per_page") == "" {
		q.Set("per_page", fmt.Sprint(githubPerPage))
	}
	key := path + "?" + q.Encode()
	etag := ""
	if rp.st.ETagURL == key {
		etag = rp.st.ETag
	}
	for page := 1; ; page++ {
		if page > 1 {
			q.Set("page", fmt.Sprint(page))
			etag = ""
		}
		var raw json.RawMessage
		resp, err := rp.get(ctx, path, q, etag, &raw)
		if err != nil {
			return nil, res, err
		}
		if page == 1 {
			res.date = resp.Date.Unix()
			if resp.NotModified {
				res.notModified = true
				return nil, res, nil
			}
			rp.st.ETag, rp.st.ETagURL = resp.ETag, key
			res.hasMore = resp.HasNext
		}
		entries, err := decode(raw)
		if err != nil {
			return nil, res, fmt.Errorf("decode GitHub listing: %w", err)
		}
		if page == 1 {
			res.firstPage = len(entries)
		}
		all = append(all, entries...)
		if !resp.HasNext || len(entries) == 0 || stop != nil && stop(&entries[len(entries)-1]) {
			return all, res, nil
		}
		if page == maxPages {
			res.truncated = true
			rp.p.logger.Warn("upstream listing truncated", "repo", rp.repo.Name, "path", path, "pages", maxPages)
			return all, res, nil
		}
	}
}

func decodeArray[T any](raw json.RawMessage) ([]T, error) {
	var out []T
	err := json.Unmarshal(raw, &out)
	return out, err
}

// floor is the earliest time at which an unknown object's event counts as
// new. Anything older was seen by an earlier poll (and since pruned) or
// predates the feed.
func (rp *repoPoll) floor() int64 {
	return max(rp.st.Baseline, rp.st.SeenThrough-int64(pollOverlap/time.Second), rp.horizon)
}

// done advances the source's clock after a successful poll.
func (rp *repoPoll) done(date int64) {
	if rp.st.Baseline == 0 {
		rp.st.Baseline = date
	}
	rp.st.SeenThrough = max(rp.st.SeenThrough, date)
}

// emit adds an event to the batch, filling in the common fields and cleaning
// all text that came from GitHub.
func (rp *repoPoll) emit(e domain.UpstreamEvent) {
	e.Source = eventSourceGitHub
	e.UpstreamRepo = rp.full
	e.Result = cleanText(e.Result, maxPollNameLen)
	e.Actor = cleanText(e.Actor, maxPollNameLen)
	e.AuthorAssociation = cleanText(e.AuthorAssociation, maxPollNameLen)
	e.Title = cleanText(e.Title, maxPollTitleLen)
	e.CommitSHA = cleanText(e.CommitSHA, maxPollNameLen)
	e.Branch = cleanText(e.Branch, maxPollNameLen)
	e.HeadRepo = cleanText(e.HeadRepo, maxPollNameLen)
	e.TargetBranch = cleanText(e.TargetBranch, maxPollNameLen)
	e.Tag = cleanText(e.Tag, maxPollNameLen)
	e.URL = cleanURL(e.URL)
	rp.batch.events = append(rp.batch.events, &e)
}

// loadItem reads an item's last known state into out, preferring changes made
// earlier in this poll.
func (rp *repoPoll) loadItem(ctx context.Context, kind, key string, out any) (bool, error) {
	it := rp.batch.items[kind+"\x00"+key]
	if it == nil {
		var err error
		it, err = rp.p.store.GetUpstreamItem(ctx, rp.repo.ID, kind, key)
		if errors.Is(err, domain.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	if err := json.Unmarshal([]byte(it.Data), out); err != nil {
		return false, fmt.Errorf("decode upstream item %s %s: %w", kind, key, err)
	}
	return true, nil
}

func (rp *repoPoll) saveItem(kind, key string, active bool, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	rp.batch.items[kind+"\x00"+key] = &domain.UpstreamItem{Kind: kind, Key: key, Data: string(data), Active: active}
	return nil
}

// cleanText makes untrusted text safe to store and print: valid UTF-8, no
// control or text-direction characters, and at most maxRunes long.
func cleanText(s string, maxRunes int) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.ToValidUTF8(s, "�") {
		switch {
		case r == '\n' || r == '\t' || r == '\r' || r == ' ' || r == ' ':
			r = ' '
		case unicode.IsControl(r),
			r == '‎', r == '‏', r == '؜',
			r >= '‪' && r <= '‮',
			r >= '⁦' && r <= '⁩':
			continue
		}
		if n == maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// cleanURL keeps only plain https links.
func cleanURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(s) > maxPollURLLen || cleanText(s, maxPollURLLen) != s {
		return ""
	}
	return s
}
