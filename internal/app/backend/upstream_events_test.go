package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/github"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	"github.com/Work-Fort/Combine/tests/testports"
)

type obj = map[string]any

// fakeGitHub serves the parts of the REST API the poller uses. Objects are
// plain maps; its clock drives both the Date header and the poller.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	now      time.Time
	issues   []obj
	pulls    []obj
	reviews  map[int][]obj
	runs     []obj
	releases []obj
	tags     map[string]string // tag -> commit
	fail     map[string]int    // path suffix -> status
	header   map[string]string
	redirect string
	requests []string
	status   []int
	auth     []string
}

const (
	fakeRepo  = "Work-Fort/Combine"
	fakeToken = "ghp_test_token_value"
)

func newFakeGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{
		t: t, now: time.Now().UTC().Truncate(time.Second),
		reviews: map[int][]obj{}, tags: map[string]string{}, fail: map[string]int{}, header: map[string]string{},
	}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) clock() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.now
}

// ts returns the fake time plus an offset as GitHub formats it.
func (g *fakeGitHub) ts(offset time.Duration) string {
	return g.now.Add(offset).Format(time.RFC3339)
}

// update changes the fake's state and advances its clock by a minute.
func (g *fakeGitHub) update(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.now = g.now.Add(time.Minute)
	if fn != nil {
		fn()
	}
	g.requests, g.status, g.auth = nil, nil, nil
}

func (g *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/repos/"+fakeRepo)
	g.requests = append(g.requests, r.URL.RequestURI())
	g.auth = append(g.auth, r.Header.Get("Authorization"))
	reply := func(code int, body any) {
		raw, _ := json.Marshal(body)
		w.Header().Set("Date", g.now.Format(http.TimeFormat))
		for k, v := range g.header {
			w.Header().Set(k, v)
		}
		if code == http.StatusOK {
			etag := fmt.Sprintf(`W/"%x"`, sha256.Sum256(raw))
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				code, raw = http.StatusNotModified, nil
			}
		}
		g.status = append(g.status, code)
		w.WriteHeader(code)
		_, _ = w.Write(raw)
	}
	if g.redirect != "" {
		w.Header().Set("Location", g.redirect+r.URL.RequestURI())
		reply(http.StatusMovedPermanently, obj{"message": "Moved Permanently"})
		return
	}
	for suffix, code := range g.fail {
		if strings.HasSuffix(path, suffix) {
			reply(code, obj{"message": "Resource not accessible by personal access token"})
			return
		}
	}

	q := r.URL.Query()
	page := func(items []obj) []obj {
		per, _ := strconv.Atoi(q.Get("per_page"))
		n, _ := strconv.Atoi(q.Get("page"))
		per, n = max(per, 1), max(n, 1)
		lo, hi := min((n-1)*per, len(items)), min(n*per, len(items))
		if hi < len(items) {
			w.Header().Set("Link", `<https://elsewhere.invalid/next>; rel="next"`)
		}
		return append([]obj{}, items[lo:hi]...)
	}
	filter := func(items []obj, sortKey string, keep func(obj) bool) []obj {
		out := []obj{}
		for _, it := range items {
			if keep == nil || keep(it) {
				out = append(out, it)
			}
		}
		sort.SliceStable(out, func(i, j int) bool { return fmt.Sprint(out[i][sortKey]) > fmt.Sprint(out[j][sortKey]) })
		return out
	}
	state := func(it obj) bool { return q.Get("state") == "all" || it["state"] == q.Get("state") }
	find := func(items []obj, key, want string) {
		for _, it := range items {
			if fmt.Sprint(it[key]) == want {
				reply(200, it)
				return
			}
		}
		reply(404, obj{"message": "Not Found"})
	}

	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/issues":
		reply(200, page(filter(g.issues, "updated_at", func(it obj) bool {
			return state(it) && (q.Get("since") == "" || fmt.Sprint(it["updated_at"]) >= q.Get("since"))
		})))
	case strings.HasPrefix(path, "/issues/"):
		find(append(append([]obj{}, g.issues...), g.pulls...), "number", parts[1])
	case path == "/pulls":
		reply(200, page(filter(g.pulls, "updated_at", state)))
	case strings.HasSuffix(path, "/reviews"):
		n, _ := strconv.Atoi(parts[1])
		reply(200, page(g.reviews[n]))
	case strings.HasPrefix(path, "/pulls/"):
		find(g.pulls, "number", parts[1])
	case path == "/actions/runs":
		runs := page(filter(g.runs, "created_at", func(it obj) bool { return q.Get("head_sha") == "" || it["head_sha"] == q.Get("head_sha") }))
		reply(200, obj{"total_count": len(g.runs), "workflow_runs": runs})
	case strings.HasPrefix(path, "/actions/runs/"):
		find(g.runs, "id", parts[2])
	case path == "/releases":
		reply(200, page(g.releases))
	case path == "/tags":
		var tags []obj
		for name, sha := range g.tags {
			tags = append(tags, obj{"name": name, "commit": obj{"sha": sha}})
		}
		reply(200, page(filter(tags, "name", nil)))
	case strings.HasPrefix(path, "/git/ref/tags/"):
		// Every fake tag is annotated.
		name := strings.TrimPrefix(path, "/git/ref/tags/")
		if _, ok := g.tags[name]; !ok {
			reply(404, obj{"message": "Not Found"})
			return
		}
		reply(200, obj{"object": obj{"type": "tag", "sha": "obj-" + name}})
	case strings.HasPrefix(path, "/git/tags/obj-"):
		reply(200, obj{"object": obj{"type": "commit", "sha": g.tags[strings.TrimPrefix(path, "/git/tags/obj-")]}})
	default:
		reply(404, obj{"message": "Not Found"})
	}
}

func (g *fakeGitHub) issue(n int, state string, created time.Duration) obj {
	it := obj{
		"number": n, "title": fmt.Sprintf("Issue %d", n), "state": state, "html_url": fmt.Sprintf("https://github.com/%s/issues/%d", fakeRepo, n),
		"user": obj{"login": "octocat"}, "author_association": "NONE", "created_at": g.ts(created), "updated_at": g.ts(created),
	}
	g.issues = append(g.issues, it)
	return it
}

func (g *fakeGitHub) pull(n int, sha string, created time.Duration) obj {
	it := obj{
		"number": n, "title": fmt.Sprintf("PR %d", n), "state": "open", "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", fakeRepo, n),
		"user": obj{"login": "octocat"}, "author_association": "CONTRIBUTOR", "created_at": g.ts(created), "updated_at": g.ts(created),
		"merge_commit_sha": "test-merge", "head": obj{"ref": "feat", "sha": sha, "repo": obj{"full_name": fakeRepo}},
		"base": obj{"ref": "master", "repo": obj{"full_name": fakeRepo}},
	}
	g.pulls = append(g.pulls, it)
	return it
}

func (g *fakeGitHub) run(id int, name, branch, sha, status, conclusion string) obj {
	it := obj{
		"id": id, "workflow_id": crc32.ChecksumIEEE([]byte(name)), "name": name, "path": ".github/workflows/" + strings.ToLower(name) + ".yml", "event": "push", "status": status,
		"conclusion": conclusion, "run_attempt": 1, "html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", fakeRepo, id),
		"head_branch": branch, "head_sha": sha, "created_at": g.ts(0), "run_started_at": g.ts(0), "updated_at": g.ts(0),
		"actor": obj{"login": "octocat"}, "head_repository": obj{"full_name": fakeRepo}, "repository": obj{"full_name": fakeRepo},
	}
	g.runs = append([]obj{it}, g.runs...) // newest first, like GitHub
	return it
}

func (g *fakeGitHub) release(id int, tag string, at time.Duration) {
	g.releases = append(g.releases, obj{
		"id": id, "tag_name": tag, "name": "Release " + tag, "html_url": "https://github.com/" + fakeRepo + "/releases/tag/" + tag,
		"target_commitish": "master", "draft": false, "author": obj{"login": "octocat"}, "published_at": g.ts(at), "created_at": g.ts(at),
	})
}

// pollEnv is a backend with one repo polling a fake GitHub.
type pollEnv struct {
	t      *testing.T
	g      *fakeGitHub
	be     *Backend
	poller *UpstreamPoller
	read   int64
}

// eachStore runs fn on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a
// disposable database, on Postgres.
func eachStore(t *testing.T, fn func(t *testing.T, st domain.Store)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		st, err := infra.Open("")
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		fn(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		st, err := infra.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.ExecContext(t.Context(), "DELETE FROM repos"); err != nil {
			t.Fatal(err)
		}
		fn(t, st)
	})
}

func newPollEnv(t *testing.T, st domain.Store) *pollEnv {
	t.Helper()
	g := newFakeGitHub(t)
	dir := t.TempDir()
	ca, token := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: g.srv.Certificate().Raw})
	if err := errors.Join(os.WriteFile(ca, caPEM, 0o600), os.WriteFile(token, []byte(fakeToken+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	be := New(t.Context(), st, BackendConfig{
		Ports:                testports.New(dir),
		Settings:             tokenFileSettings(t, st, dir, "work-fort="+token),
		UpstreamAllowedHosts: []string{"github.com", "127.0.0.1"},
		UpstreamAllowPrivate: true, UpstreamCACert: ca, ForgeAdapters: githubAdapter(g.srv.URL),
	}, log.New(io.Discard))
	e := &pollEnv{t: t, g: g, be: be}
	e.restart()
	e.createRepo()
	return e
}

// restart replaces the poller, dropping everything it kept in memory.
func (e *pollEnv) restart() {
	e.t.Helper()
	p, err := e.be.NewUpstreamPoller()
	if err != nil {
		e.t.Fatal(err)
	}
	p.now = e.g.clock
	e.poller = p
}

// githubAdapter is the GitHub adapter with its API at apiURL.
func githubAdapter(apiURL string) map[string]domain.ForgeAdapter {
	return map[string]domain.ForgeAdapter{domain.ForgeProviderGitHub: github.Adapter{APIURL: apiURL, NewTransport: outbound.NewTransport}}
}

// reader reads the fake repository like the poller does.
func (e *pollEnv) reader() domain.ForgeEventReader {
	e.t.Helper()
	ref, ok := domain.ForgeRepoFromURL("https://github.com/" + fakeRepo)
	if !ok {
		e.t.Fatal("not a forge repository")
	}
	r, err := e.poller.events[domain.ForgeProviderGitHub].Open(e.t.Context(), ref)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *pollEnv) createRepo() {
	e.t.Helper()
	if err := e.be.store.CreateRepo(e.t.Context(), &domain.Repo{
		Name: "combine", UpstreamURL: "git@github.com:" + fakeRepo + ".git", UpstreamEvents: true,
	}); err != nil {
		e.t.Fatal(err)
	}
	if err := os.MkdirAll(repoPath(e.be, "combine"), 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *pollEnv) repo() *domain.Repo {
	e.t.Helper()
	r, err := e.be.store.GetRepoByName(e.t.Context(), "combine")
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *pollEnv) pollErr() error {
	return e.poller.PollRepo(e.t.Context(), e.repo(), 30)
}

// poll polls once and returns the new events.
func (e *pollEnv) poll() []*domain.UpstreamEvent {
	e.t.Helper()
	if err := e.pollErr(); err != nil {
		e.t.Fatalf("poll: %v", err)
	}
	return e.unread()
}

func (e *pollEnv) unread() []*domain.UpstreamEvent {
	e.t.Helper()
	page, err := e.be.UpstreamEvents(e.t.Context(), "combine", e.read, 500)
	if err != nil {
		e.t.Fatal(err)
	}
	e.read = page.NextAfter
	return page.Events
}

// step changes the fake, polls, and checks the new events, written as
// "type.action[=result][ ref]" in feed order.
func (e *pollEnv) step(fn func(), want ...string) []*domain.UpstreamEvent {
	e.t.Helper()
	e.g.update(fn)
	events := e.poll()
	e.want(events, want...)
	return events
}

func (e *pollEnv) want(events []*domain.UpstreamEvent, want ...string) {
	e.t.Helper()
	var got []string
	for _, ev := range events {
		s := ev.Type + "." + ev.Action
		if ev.Result != "" {
			s += "=" + ev.Result
		}
		switch {
		case ev.Number != 0:
			s += fmt.Sprintf(" #%d", ev.Number)
		case ev.Type == "release":
			s += " " + ev.Tag
		}
		got = append(got, s)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		e.t.Fatalf("events:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func (e *pollEnv) status(source string) *domain.UpstreamPollState {
	e.t.Helper()
	states, err := e.be.UpstreamPollStates(e.t.Context(), e.repo())
	if err != nil {
		e.t.Fatal(err)
	}
	for _, s := range states {
		if s.Source == source {
			return s
		}
	}
	e.t.Fatalf("no poll state for %s", source)
	return nil
}

func TestUpstreamEvents_BackfillAndIssues(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		events := e.step(func() {
			e.g.issue(1, "open", -48*time.Hour)["title"] = "bad\x1b[31m‮ title\n" + strings.Repeat("x", 500)
			old := e.g.issue(2, "closed", -72*time.Hour)
			old["closed_at"] = e.g.ts(-60 * time.Hour)
			e.g.issue(3, "open", -47*time.Hour)["pull_request"] = obj{"url": "x"}
			e.g.pull(3, "sha-a", -47*time.Hour)
		}, "issue.opened #1", "pull_request.opened #3")
		for _, ev := range events {
			if !ev.Backfill || ev.Source != "github" || ev.Repo != "combine" || ev.UpstreamRepo != fakeRepo {
				t.Errorf("backfill event = %+v", ev)
			}
		}
		if title := events[0].Title; strings.ContainsAny(title, "\x1b\n‮") || len(title) != maxPollTitleLen {
			t.Errorf("title not cleaned: %q", title)
		}

		// A comment on an issue closed before the feed began is not news.
		e.step(func() { e.g.issues[1]["updated_at"] = e.g.ts(0) })

		var is obj
		live := e.step(func() { is = e.g.issue(5, "open", 0) }, "issue.opened #5")
		if live[0].Backfill || live[0].Actor != "octocat" || live[0].ID != "github:issue:5:opened" {
			t.Errorf("live event = %+v", live[0])
		}
		closeIssue := func() {
			is["state"], is["closed_at"], is["updated_at"], is["closed_by"] = "closed", e.g.ts(0), e.g.ts(0), obj{"login": "hubot"}
		}
		if ev := e.step(closeIssue, "issue.closed #5")[0]; ev.Actor != "hubot" || ev.AuthorAssociation != "NONE" {
			t.Errorf("closed event = %+v", ev)
		}
		e.step(func() { is["state"], is["closed_at"], is["updated_at"] = "open", nil, e.g.ts(0) }, "issue.reopened #5")
		e.step(closeIssue, "issue.closed #5")
		// Opened and closed between two polls.
		e.step(func() {
			i := e.g.issue(6, "closed", -30*time.Second)
			i["closed_at"], i["updated_at"] = e.g.ts(0), e.g.ts(0)
		}, "issue.opened #6", "issue.closed #6")
		// Old closed issue reopened.
		e.step(func() {
			i := e.g.issues[1]
			i["state"], i["state_reason"], i["closed_at"], i["updated_at"] = "open", "reopened", nil, e.g.ts(0)
		}, "issue.reopened #2")
	})
}

func TestUpstreamEvents_PullRequestsAndReviews(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.step(nil)
		var pr obj
		e.step(func() { pr = e.g.pull(7, "sha-a", 0) }, "pull_request.opened #7")
		ev := e.step(func() { pr["head"].(obj)["sha"], pr["updated_at"] = "sha-b", e.g.ts(0) }, "pull_request.updated #7")[0]
		if ev.CommitSHA != "sha-b" || ev.HeadRepo != fakeRepo || ev.Branch != "feat" {
			t.Errorf("updated = %+v", ev)
		}

		review := func(id int, state string) {
			e.g.reviews[7] = append(e.g.reviews[7], obj{
				"id": id, "state": state, "user": obj{"login": "rev"}, "author_association": "MEMBER",
				"submitted_at": e.g.ts(0), "commit_id": "sha-b", "html_url": "https://github.com/r",
			})
			pr["updated_at"] = e.g.ts(0)
		}
		ev = e.step(func() { review(1, "CHANGES_REQUESTED") }, "review.submitted=changes_requested #7")[0]
		if ev.AuthorAssociation != "MEMBER" || ev.Actor != "rev" {
			t.Errorf("review = %+v", ev)
		}
		// Submitted in the same second as the last one, so the PR looks unchanged.
		e.g.mu.Lock()
		review(2, "COMMENTED")
		e.g.mu.Unlock()
		e.want(e.poll(), "review.submitted=commented #7")
		e.step(func() { review(3, "APPROVED") }, "review.submitted=approved #7")
		e.step(nil)
		e.step(nil)
		for _, r := range e.g.requests {
			if strings.Contains(r, "/reviews") {
				t.Errorf("reviews of an unchanged PR were fetched: %s", r)
			}
		}

		ev = e.step(func() {
			pr["state"], pr["closed_at"], pr["merged_at"], pr["updated_at"] = "closed", e.g.ts(0), e.g.ts(0), e.g.ts(0)
			pr["merge_commit_sha"], pr["merged_by"] = "sha-merge", obj{"login": "boss"}
		}, "pull_request.merged #7")[0]
		if ev.CommitSHA != "sha-merge" || ev.Actor != "boss" || ev.AuthorAssociation != "CONTRIBUTOR" {
			t.Errorf("merged = %+v", ev)
		}

		// Closed without merging, then reopened. The head lives in a fork.
		e.step(func() {
			p := e.g.pull(8, "sha-f", 0)
			p["head"].(obj)["ref"], p["head"].(obj)["repo"] = "master", obj{"full_name": "mallory/Combine"}
		}, "pull_request.opened #8")
		p := e.g.pulls[1]
		ev = e.step(func() {
			p["state"], p["closed_at"], p["updated_at"], p["closed_by"] = "closed", e.g.ts(0), e.g.ts(0), obj{"login": "boss"}
		}, "pull_request.closed #8")[0]
		if ev.HeadRepo != "mallory/Combine" || ev.Actor != "boss" {
			t.Errorf("closed = %+v", ev)
		}
		e.step(func() { p["state"], p["closed_at"], p["updated_at"] = "open", nil, e.g.ts(0) }, "pull_request.reopened #8")
	})
}

func TestUpstreamEvents_CI(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.step(func() { e.g.run(1, "CI", "master", "old", "completed", "success") },
			"workflow_run.started", "workflow_run.completed=success", "ci.completed=success")

		finish := func(r obj, conclusion string) {
			r["status"], r["conclusion"], r["updated_at"] = "completed", conclusion, e.g.ts(0)
		}
		// Two workflows on a PR branch; one fails, one is skipped.
		var ci, lint obj
		e.step(func() {
			ci = e.g.run(10, "CI", "feat", "abc", "queued", "")
			lint = e.g.run(11, "Lint", "feat", "abc", "in_progress", "")
			e.g.run(12, "Docs", "feat", "abc", "completed", "skipped")
		}, "workflow_run.started", "workflow_run.completed=skipped")
		e.step(func() { finish(lint, "success") }, "workflow_run.completed=success")
		e.step(func() { finish(ci, "failure") }, "workflow_run.started", "workflow_run.completed=failure")
		ev := e.step(nil, "ci.completed=failure")[0]
		if ev.Branch != "feat" || ev.CommitSHA != "abc" || ev.HeadRepo != fakeRepo || ev.Title != "CI" || ev.Backfill {
			t.Errorf("ci = %+v", ev)
		}
		first := ev.ID
		e.step(nil)

		// Re-run with the same outcome: no second overall result.
		rerun := func() {
			ci["run_attempt"] = ci["run_attempt"].(int) + 1
			ci["status"], ci["conclusion"], ci["run_started_at"], ci["updated_at"] = "in_progress", nil, e.g.ts(0), e.g.ts(0)
		}
		e.step(rerun, "workflow_run.started")
		e.step(func() { finish(ci, "timed_out") }, "workflow_run.completed=timed_out")
		e.step(nil)
		// Re-run that fixes it.
		e.step(rerun, "workflow_run.started")
		e.step(func() { finish(ci, "success") }, "workflow_run.completed=success")
		if ev = e.step(nil, "ci.completed=success")[0]; ev.ID == first {
			t.Errorf("changed result reused event id %s", first)
		}

		// The same commit on master, and a fork branch also called master,
		// each get their own result.
		e.step(func() {
			e.g.run(20, "CI", "master", "abc", "completed", "failure")
			e.g.run(21, "CI", "master", "abc", "completed", "success")["head_repository"] = obj{"full_name": "mallory/Combine"}
		}, "workflow_run.started", "workflow_run.completed=failure", "workflow_run.started", "workflow_run.completed=success")
		results := map[string]string{}
		for _, ev := range e.step(nil, e.ciOrder("failure", "success")...) {
			results[ev.HeadRepo+":"+ev.Branch] = ev.Result
		}
		if results[fakeRepo+":master"] != "failure" || results["mallory/Combine:master"] != "success" {
			t.Errorf("per-repo results = %v", results)
		}

		// A run awaiting approval has not completed, whatever its status says.
		var wait obj
		e.step(func() { wait = e.g.run(40, "CI", "feat", "ghi", "completed", "action_required") })
		e.step(nil)
		e.step(func() { finish(wait, "success") }, "workflow_run.started", "workflow_run.completed=success")
		e.step(nil, "ci.completed=success")
	})
}

// Runs seen by the poller refresh the stored CI state of their commit.
func TestUpstreamEvents_RefreshCIState(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		owner, name, _ := strings.Cut(fakeRepo, "/")
		ref := domain.ForgeRepoRef{Host: "github.com", Owner: owner, Name: name}
		f := fake.New()
		f.Put(ref, forgetest.FixtureSettings(), forgetest.FixtureRules())
		f.PutChecks(ref, "aaaaaaa", nil)
		e.be.cfg.Forge = f
		stored := func() string {
			t.Helper()
			waitCI(t, e.be)
			states, err := st.ListForgeCIStates(t.Context(), 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(states) != 1 || states[0].Repo != "combine" || states[0].SHA != "bbbbbbb" {
				t.Fatalf("stored states = %+v", states)
			}
			return states[0].State
		}

		// History is not worth a request.
		e.step(func() { e.g.run(1, "CI", "master", "aaaaaaa", "completed", "success") },
			"workflow_run.started", "workflow_run.completed=success", "ci.completed=success")
		var run obj
		f.PutChecks(ref, "bbbbbbb", []domain.ForgeCheck{{Name: "ci", State: "pending", CheckID: 1}})
		e.step(func() { run = e.g.run(2, "CI", "feat", "bbbbbbb", "in_progress", "") }, "workflow_run.started")
		if got := stored(); got != ForgeCIStatePending {
			t.Errorf("running = %q", got)
		}
		// Another check failed, though the run passed.
		f.PutChecks(ref, "bbbbbbb", []domain.ForgeCheck{{Name: "ci", State: "success", CheckID: 1}, {Name: "ext", State: "failure", CheckID: 2}})
		e.step(func() {
			run["status"], run["conclusion"], run["updated_at"] = "completed", "success", e.g.ts(0)
		}, "workflow_run.completed=success")
		if got := stored(); got != ForgeCIStateFailing {
			t.Errorf("finished = %q", got)
		}
	})
}

func TestUpstreamEvents_CICancelled(t *testing.T) {
	// run is a finished run of the workflow with the given id.
	type run struct {
		name, conclusion string
		workflow         int
	}
	const noEvent = ""
	// The names have no commas: they become part of the token file's path, and
	// commas separate the entries of upstream_token_files.
	for name, tc := range map[string]struct {
		runs   []run // oldest first, ids from 1
		result string
		title  string
		decide int // id of the run that url links to
	}{
		"one success and one cancelled":   {[]run{{"Screen readers", "success", 1}, {"CI", "cancelled", 2}}, "cancelled", "CI", 2},
		"cancelled before the success":    {[]run{{"CI", "cancelled", 2}, {"Screen readers", "success", 1}}, "cancelled", "CI", 1},
		"only cancelled":                  {[]run{{"CI", "cancelled", 1}}, "cancelled", "CI", 1},
		"several cancelled":               {[]run{{"CI", "cancelled", 1}, {"Docs", "success", 2}, {"Lint", "cancelled", 3}}, "cancelled", "CI, Lint", 3},
		"failure and cancelled":           {[]run{{"CI", "failure", 1}, {"Lint", "cancelled", 2}}, "failure", "CI", 1},
		"replaced by a success":           {[]run{{"CI", "cancelled", 1}, {"CI", "success", 1}}, "success", "CI", 2},
		"replaced by a skipped run":       {[]run{{"Lint", "success", 2}, {"CI", "cancelled", 1}, {"CI", "skipped", 1}}, "success", "Lint", 1},
		"only a skipped replacement":      {[]run{{"CI", "cancelled", 1}, {"CI", "neutral", 1}}, noEvent, "", 0},
		"cancelled after a success":       {[]run{{"CI", "success", 1}, {"CI", "cancelled", 1}}, "cancelled", "CI", 2},
		"renamed workflow":                {[]run{{"CI", "cancelled", 1}, {"Build", "success", 1}}, "success", "Build", 2},
		"other workflow of the same name": {[]run{{"CI", "cancelled", 1}, {"CI", "success", 2}}, "cancelled", "CI", 1},
	} {
		t.Run(name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, st domain.Store) {
				e := newPollEnv(t, st)
				e.step(nil)
				e.g.update(func() {
					for i, r := range tc.runs {
						e.g.run(i+1, r.name, "feat", "abc", "completed", r.conclusion)["workflow_id"] = r.workflow
					}
				})
				for _, ev := range e.poll() {
					if ev.Type != "workflow_run" {
						t.Fatalf("event before the runs settled: %+v", ev)
					}
				}
				if tc.result == noEvent {
					e.step(nil)
					return
				}
				ev := e.step(nil, "ci.completed="+tc.result)[0]
				if want := fmt.Sprintf("https://github.com/%s/actions/runs/%d", fakeRepo, tc.decide); ev.URL != want || ev.Title != tc.title {
					t.Errorf("url, title = %q, %q; want %q, %q", ev.URL, ev.Title, want, tc.title)
				}
				e.step(nil)
			})
		})
	}
}

func (e *pollEnv) rerun(r obj, conclusion string) func() {
	return func() {
		r["run_attempt"] = r["run_attempt"].(int) + 1
		r["conclusion"], r["run_started_at"], r["updated_at"] = conclusion, e.g.ts(0), e.g.ts(0)
	}
}

func TestUpstreamEvents_CICancelledRerun(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.step(nil)
		var ci obj
		e.step(func() {
			e.g.run(1, "Lint", "feat", "abc", "completed", "success")
			ci = e.g.run(2, "CI", "feat", "abc", "completed", "cancelled")
		}, "workflow_run.started", "workflow_run.completed=success", "workflow_run.started", "workflow_run.completed=cancelled")
		ids := map[string]bool{e.step(nil, "ci.completed=cancelled")[0].ID: true}
		for _, result := range []string{"success", "cancelled"} {
			e.step(e.rerun(ci, result), "workflow_run.started", "workflow_run.completed="+result)
			ids[e.step(nil, "ci.completed="+result)[0].ID] = true
		}
		if len(ids) != 3 {
			t.Errorf("changed results reused event ids: %v", ids)
		}
		// Cancelled again: nothing new.
		e.step(e.rerun(ci, "cancelled"), "workflow_run.started", "workflow_run.completed=cancelled")
		e.step(nil)
	})
}

// downgradeCommit rewrites a commit's stored state to what versions without
// the cancelled result left behind.
func (e *pollEnv) downgradeCommit(branch, sha, result string) {
	e.t.Helper()
	ctx, st, id := e.t.Context(), e.be.store, e.repo().ID
	it, err := st.GetUpstreamItem(ctx, id, itemCommit, commitKey(fakeRepo, branch, sha))
	if err != nil {
		e.t.Fatal(err)
	}
	c := &commitState{}
	if err := json.Unmarshal([]byte(it.Data), c); err != nil {
		e.t.Fatal(err)
	}
	c.Result = result
	for _, r := range c.Runs {
		r.WorkflowID = 0
	}
	data, err := json.Marshal(c)
	if err != nil {
		e.t.Fatal(err)
	}
	if strings.Contains(string(data), "workflow_id") {
		e.t.Fatalf("not the old format: %s", data)
	}
	it.Data = string(data)
	feed, err := st.EnsureUpstreamFeed(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := st.CommitUpstreamPoll(ctx, &domain.UpstreamPollCommit{
		Feed: feed, State: e.status("workflow_runs"), Items: []*domain.UpstreamItem{it}, RecordedAt: e.g.clock(),
	}); err != nil {
		e.t.Fatal(err)
	}
	e.restart()
}

func TestUpstreamEvents_CIStoredByOlderVersion(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.step(nil)
		// Two files share the name CI; the first one's run was cancelled.
		var second obj
		e.step(func() {
			e.g.run(1, "CI", "feat", "abc", "completed", "cancelled")["workflow_id"] = 1
			second = e.g.run(2, "CI", "feat", "abc", "completed", "success")
			second["workflow_id"] = 2
		}, "workflow_run.started", "workflow_run.completed=cancelled", "workflow_run.started", "workflow_run.completed=success")
		e.step(nil, "ci.completed=cancelled")
		e.downgradeCommit("feat", "abc", "success")

		// Nothing new, neither from an unchanged listing nor from one that
		// changed because of another commit.
		e.step(nil)
		e.step(func() { e.g.run(3, "CI", "feat", "other", "completed", "skipped") }, "workflow_run.completed=skipped")
		e.step(nil)
		// Once a run changes, the result is decided by the current rules, and
		// the listing has told which workflow each run belongs to.
		e.step(e.rerun(second, "success"), "workflow_run.started", "workflow_run.completed=success")
		if ev := e.step(nil, "ci.completed=cancelled")[0]; !strings.HasSuffix(ev.URL, "/runs/1") {
			t.Errorf("url = %s", ev.URL)
		}
	})

	// Runs that are no longer listed keep no workflow id, so the name decides.
	for name, want := range map[string]string{"CI": "success", "Lint": "cancelled"} {
		t.Run("by name/"+name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, st domain.Store) {
				e := newPollEnv(t, st)
				e.step(nil)
				e.step(func() { e.g.run(1, "CI", "feat", "abc", "completed", "cancelled") },
					"workflow_run.started", "workflow_run.completed=cancelled")
				e.step(nil, "ci.completed=cancelled")
				e.downgradeCommit("feat", "abc", "")
				e.step(func() { e.g.runs = nil })
				e.step(nil)
				e.step(func() { e.g.run(2, name, "feat", "abc", "completed", "success") },
					"workflow_run.started", "workflow_run.completed=success")
				e.step(nil, "ci.completed="+want)
			})
		})
	}
}

// ciOrder returns ci results in the order their commit keys sort in.
func (e *pollEnv) ciOrder(own, fork string) []string {
	if commitKey(fakeRepo, "master", "abc") < commitKey("mallory/Combine", "master", "abc") {
		return []string{"ci.completed=" + own, "ci.completed=" + fork}
	}
	return []string{"ci.completed=" + fork, "ci.completed=" + own}
}

func TestUpstreamEvents_Releases(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.step(func() {
			e.g.tags["v1.0.0"] = "sha-1"
			e.g.release(100, "v1.0.0", -48*time.Hour)
			r := e.g.run(1, "Release", "master", "sha-1", "completed", "success")
			for _, k := range []string{"created_at", "run_started_at", "updated_at"} {
				r[k] = e.g.ts(-47 * time.Hour)
			}
		}, "workflow_run.started", "workflow_run.completed=success", "ci.completed=success", "release.published v1.0.0", "release.ready v1.0.0")

		// target_commitish is "master"; the tag decides the commit. The run of
		// a pull request or an unrelated commit must not count.
		var run obj
		ev := e.step(func() {
			e.g.tags["v1.1.0"] = "sha-2"
			run = e.g.run(2, "Release", "master", "sha-2", "in_progress", "")
			e.g.run(3, "Release", "master", "sha-3", "completed", "success")["event"] = "pull_request"
			e.g.run(4, "Release", "feat", "sha-2", "completed", "success")["event"] = "pull_request"
			e.g.release(101, "v1.1.0", 0)
		}, "workflow_run.started", "workflow_run.started", "workflow_run.completed=success", "workflow_run.started", "workflow_run.completed=success",
			"release.published v1.1.0")
		if got := ev[len(ev)-1]; got.CommitSHA != "sha-2" || got.Backfill {
			t.Errorf("published = %+v", got)
		}
		e.step(nil, "ci.completed=success", "ci.completed=success")
		e.step(func() { run["status"], run["conclusion"], run["updated_at"] = "completed", "failure", e.g.ts(0) },
			"workflow_run.completed=failure", "release.failed v1.1.0")
		e.step(nil, "ci.completed=failure")
		ready := e.step(func() {
			run["run_attempt"], run["conclusion"], run["run_started_at"], run["updated_at"] = 2, "success", e.g.ts(0), e.g.ts(0)
		}, "workflow_run.started", "workflow_run.completed=success", "release.ready v1.1.0")[2]
		if ready.RunID != 2 || ready.RunAttempt != 2 || ready.Tag != "v1.1.0" || ready.CommitSHA != "sha-2" {
			t.Errorf("ready = %+v", ready)
		}
		e.step(nil, "ci.completed=success")

		// The workflow can fail before it creates a release or even a tag.
		e.step(func() { e.g.run(5, "Release", "master", "sha-4", "completed", "failure") },
			"workflow_run.started", "workflow_run.completed=failure", "release.failed ")
	})
}

// publicTags sets the repo's upstream_public_tags.
func (e *pollEnv) publicTags(patterns ...string) {
	e.t.Helper()
	r := e.repo()
	r.UpstreamPublicTags = patterns
	if err := e.be.store.UpdateRepo(e.t.Context(), r); err != nil {
		e.t.Fatal(err)
	}
}

// activeReleases lists the tags of the releases still polled for their run.
func (e *pollEnv) activeReleases() []string {
	e.t.Helper()
	items, err := e.be.store.ListActiveUpstreamItems(e.t.Context(), e.repo().ID, itemRelease)
	if err != nil {
		e.t.Fatal(err)
	}
	var tags []string
	for _, it := range items {
		var st releaseState
		if err := json.Unmarshal([]byte(it.Data), &st); err != nil {
			e.t.Fatal(err)
		}
		tags = append(tags, st.Tag)
	}
	slices.Sort(tags)
	return tags
}

func TestPublicTagPatternSkipsClientTags(t *testing.T) {
	rp := &repoPoll{repo: &domain.Repo{UpstreamPublicTags: []string{"v*"}}}
	for tag, want := range map[string]bool{"v0.19.0": true, "client/ts/v0.19.0": false} {
		if got := rp.publicTag(tag); got != want {
			t.Errorf("publicTag(%q) = %v, want %v", tag, got, want)
		}
	}
	rp.repo.UpstreamPublicTags = nil
	if !rp.publicTag("client/ts/v0.19.0") {
		t.Error("without patterns every tag is public")
	}
}

// Sharkfin's Release run failed before tagging, on a commit that another
// workflow had released as client/ts/v0.19.0.
func TestUpstreamEvents_ReleaseFailedBeforeTaggingBesideOtherTag(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.publicTags("v*")
		e.step(nil)
		e.step(func() {
			e.g.tags["client/ts/v0.19.0"] = "c565dfd"
			e.g.run(1, "Client", "master", "c565dfd", "completed", "success")
			e.g.run(2, "Release", "master", "c565dfd", "completed", "failure")
			e.g.release(100, "client/ts/v0.19.0", 0)
		}, "workflow_run.started", "workflow_run.completed=success", "workflow_run.started", "workflow_run.completed=failure",
			"release.failed ", "release.published client/ts/v0.19.0")
		if got := e.activeReleases(); len(got) != 0 {
			t.Errorf("active releases = %v", got)
		}
		e.step(nil, "ci.completed=failure")

		// A later successful Release run on that commit is not its release.
		e.step(func() { e.g.run(3, "Release", "master", "c565dfd", "completed", "success") },
			"workflow_run.started", "workflow_run.completed=success")
	})
}

// Two workflows release from one commit: Release makes v1.0.0, Client makes
// client/ts/v1.0.0. Each order of run and release reports one failure under
// v1.0.0 and one ready, and nothing for the client release.
func TestUpstreamEvents_TwoReleaseWorkflowsOnOneCommit(t *testing.T) {
	t.Run("run first", func(t *testing.T) {
		eachStore(t, func(t *testing.T, st domain.Store) {
			e := newPollEnv(t, st)
			e.publicTags("v*")
			e.step(nil)
			var run obj
			ev := e.step(func() {
				e.g.tags["v1.0.0"], e.g.tags["client/ts/v1.0.0"] = "sha-1", "sha-1"
				run = e.g.run(1, "Release", "master", "sha-1", "completed", "failure")
			}, "workflow_run.started", "workflow_run.completed=failure", "release.failed v1.0.0")
			if failed := ev[2]; failed.Tag != "v1.0.0" || failed.RunID != 1 {
				t.Errorf("failed = %+v", failed)
			}
			e.step(func() {
				e.g.release(100, "client/ts/v1.0.0", 0)
				e.g.release(101, "v1.0.0", 0)
			}, "ci.completed=failure", "release.published v1.0.0", "release.published client/ts/v1.0.0")
			if got := e.activeReleases(); !slices.Equal(got, []string{"v1.0.0"}) {
				t.Errorf("active releases = %v", got)
			}
			e.step(func() {
				run["run_attempt"], run["conclusion"], run["run_started_at"], run["updated_at"] = 2, "success", e.g.ts(0), e.g.ts(0)
			}, "workflow_run.started", "workflow_run.completed=success", "release.ready v1.0.0")
		})
	})
	t.Run("release first", func(t *testing.T) {
		eachStore(t, func(t *testing.T, st domain.Store) {
			e := newPollEnv(t, st)
			e.publicTags("v*")
			e.step(nil)
			var run obj
			e.step(func() {
				e.g.tags["v1.0.0"], e.g.tags["client/ts/v1.0.0"] = "sha-1", "sha-1"
				e.g.release(100, "client/ts/v1.0.0", 0)
				e.g.release(101, "v1.0.0", 0)
				run = e.g.run(1, "Release", "master", "sha-1", "in_progress", "")
			}, "workflow_run.started", "release.published v1.0.0", "release.published client/ts/v1.0.0")
			e.step(func() { run["status"], run["conclusion"], run["updated_at"] = "completed", "failure", e.g.ts(0) },
				"workflow_run.completed=failure", "release.failed v1.0.0")
			e.step(nil, "ci.completed=failure")
			e.step(func() {
				run["run_attempt"], run["conclusion"], run["run_started_at"], run["updated_at"] = 2, "success", e.g.ts(0), e.g.ts(0)
			}, "workflow_run.started", "workflow_run.completed=success", "release.ready v1.0.0")
			if got := e.activeReleases(); len(got) != 0 {
				t.Errorf("active releases = %v", got)
			}
		})
	})
}

// Two workflows each make a public tag on one commit. The runs do not say
// which tag they built, so both releases are ready once every run succeeded.
func TestUpstreamEvents_TwoPublicTagsOnOneCommit(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.publicTags("v*", "witness-v*")
		e.step(nil)
		var witness obj
		e.step(func() {
			e.g.tags["v1.0.0"], e.g.tags["witness-v0.1.0"] = "sha-1", "sha-1"
			e.g.release(100, "v1.0.0", 0)
			e.g.release(101, "witness-v0.1.0", 0)
			e.g.run(1, "Release", "master", "sha-1", "completed", "success")
			witness = e.g.run(2, "Release Witness", "master", "sha-1", "in_progress", "")
		}, "workflow_run.started", "workflow_run.completed=success", "workflow_run.started",
			"release.published witness-v0.1.0", "release.published v1.0.0")
		e.step(func() {
			witness["status"], witness["conclusion"], witness["updated_at"] = "completed", "failure", e.g.ts(0)
		},
			"workflow_run.completed=failure")
		e.step(nil, "ci.completed=failure")
		if got := e.activeReleases(); len(got) != 2 {
			t.Errorf("active releases after a failed run = %v", got)
		}
		e.step(func() {
			witness["run_attempt"], witness["conclusion"], witness["run_started_at"], witness["updated_at"] = 2, "success", e.g.ts(0), e.g.ts(0)
		}, "workflow_run.started", "workflow_run.completed=success", "release.ready v1.0.0", "release.ready witness-v0.1.0")
		if got := e.activeReleases(); len(got) != 0 {
			t.Errorf("active releases = %v", got)
		}
	})
}

// A run started by a tag is reported under that tag, even with other public
// tags on its commit; a run from a branch there names no tag.
func TestUpstreamEvents_TagTriggeredReleaseRun(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.publicTags("v*")
		e.step(nil)
		e.step(func() {
			e.g.tags["v1.0.0"], e.g.tags["v1.0.1"] = "sha-1", "sha-1"
			e.g.run(1, "Release", "v1.0.1", "sha-1", "completed", "failure")
			e.g.run(2, "Release", "master", "sha-1", "completed", "failure")
		}, "workflow_run.started", "workflow_run.completed=failure", "release.failed v1.0.1",
			"workflow_run.started", "workflow_run.completed=failure", "release.failed ")
	})
}

// Without upstream_public_tags every tag is the release workflow's, as before.
func TestUpstreamEvents_ReleaseWithoutTagPatterns(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.step(nil)
		e.step(func() {
			e.g.tags["client/ts/v0.19.0"] = "sha-1"
			e.g.run(1, "Release", "master", "sha-1", "completed", "success")
			e.g.release(100, "client/ts/v0.19.0", 0)
		}, "workflow_run.started", "workflow_run.completed=success", "release.published client/ts/v0.19.0", "release.ready client/ts/v0.19.0")
	})
}

func TestUpstreamEvents_DedupeAndConditionalRequests(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.step(func() {
			e.g.issue(1, "open", -time.Hour)
			e.g.pull(2, "sha", -time.Hour)
			e.g.run(3, "CI", "master", "sha", "completed", "success")
		}, "issue.opened #1", "pull_request.opened #2", "workflow_run.started", "workflow_run.completed=success", "ci.completed=success")
		e.step(nil) // the request URLs settle
		for range 2 {
			e.restart()
			e.step(nil)
			if len(e.g.status) == 0 {
				t.Fatal("no requests")
			}
			for i, code := range e.g.status {
				if code != http.StatusNotModified {
					t.Errorf("unchanged %s returned %d, want 304", e.g.requests[i], code)
				}
			}
		}
		for _, a := range e.g.auth {
			if a != "Bearer "+fakeToken {
				t.Errorf("authorization = %q", a)
			}
		}

		// Losing the cursors replays everything; event IDs prevent duplicates.
		repo := e.repo()
		feed, err := st.EnsureUpstreamFeed(t.Context(), repo.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range pollSources {
			if err := st.CommitUpstreamPoll(t.Context(), &domain.UpstreamPollCommit{
				Feed: feed, State: &domain.UpstreamPollState{Source: s.name, State: "{}"}, RecordedAt: e.g.clock(),
			}); err != nil {
				t.Fatal(err)
			}
		}
		e.step(nil)
	})
}

func TestUpstreamEvents_PagingAndRetention(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.g.update(func() {
			for i := 1; i <= 250; i++ {
				e.g.issue(i, "open", time.Duration(i-1000)*time.Minute)
			}
		})
		if err := e.pollErr(); err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		var after int64
		for pageNo, want := range []int{100, 100, 50} {
			page, err := e.be.UpstreamEvents(ctx, "combine", after, 100)
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Events) != want || page.HasMore != (pageNo < 2) || page.LatestSeq != 250 || page.OldestSeq != 1 || page.FeedID == "" {
				t.Fatalf("page %d: %d events, %+v", pageNo, len(page.Events), page)
			}
			for _, ev := range page.Events {
				after++
				if ev.Seq != after || ev.Number != after {
					t.Fatalf("seq %d number %d, want %d", ev.Seq, ev.Number, after)
				}
			}
			if page.NextAfter != after {
				t.Fatalf("next_after = %d", page.NextAfter)
			}
		}
		if page, err := e.be.UpstreamEvents(ctx, "combine", 999, 100); err != nil || page.NextAfter != 999 || page.Events == nil || len(page.Events) != 0 {
			t.Fatalf("empty page = %+v, %v", page, err)
		}

		// More than a page of changes at once.
		e.read = 250
		e.g.update(func() {
			for _, is := range e.g.issues[:150] {
				is["state"], is["closed_at"], is["updated_at"] = "closed", e.g.ts(0), e.g.ts(0)
			}
		})
		if got := e.poll(); len(got) != 150 {
			t.Fatalf("closed events = %d, want 150", len(got))
		}

		// The newest event survives pruning, so readers can see the gap.
		e.step(func() { e.g.now = e.g.now.Add(31 * 24 * time.Hour) })
		if n, err := st.PruneUpstreamEvents(ctx, retentionHorizon(e.g.clock(), 30)); err != nil || n != 399 {
			t.Fatalf("pruned %d, %v", n, err)
		}
		page, err := e.be.UpstreamEvents(ctx, "combine", 10, 100)
		if err != nil || page.OldestSeq != 400 || page.LatestSeq != 400 || len(page.Events) != 1 {
			t.Fatalf("after pruning = %+v, %v", page, err)
		}
		// Pruned history does not come back when an old issue is touched.
		e.read = 400
		e.step(func() { e.g.issues[0]["updated_at"] = e.g.ts(0) })
	})
}

func TestUpstreamEvents_FeedIdentity(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		ctx := t.Context()
		e.step(func() { e.g.issue(1, "open", -time.Hour) }, "issue.opened #1")
		feedID := func() string {
			page, err := e.be.UpstreamEvents(ctx, "combine", 0, 1)
			if err != nil {
				t.Fatal(err)
			}
			return page.FeedID
		}
		first := feedID()

		// A poll that raced with deletion must not write into the new feed.
		stale, err := st.EnsureUpstreamFeed(ctx, e.repo().ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteRepoByName(ctx, "combine"); err != nil {
			t.Fatal(err)
		}
		e.be.cache.Delete("combine")
		e.createRepo()
		if page, err := e.be.UpstreamEvents(ctx, "combine", 0, 10); err != nil || len(page.Events) != 0 || page.LatestSeq != 0 {
			t.Fatalf("re-added repo has events: %+v, %v", page, err)
		}
		err = st.CommitUpstreamPoll(ctx, &domain.UpstreamPollCommit{Feed: stale, State: &domain.UpstreamPollState{Source: "issues"}, RecordedAt: time.Now()})
		if !errors.Is(err, domain.ErrUpstreamFeedChanged) {
			t.Fatalf("stale commit: %v", err)
		}
		e.read = 0
		e.step(nil, "issue.opened #1")
		second := feedID()
		if first == "" || second == first {
			t.Fatalf("feed_id %q after re-adding, was %q", second, first)
		}

		// The same repo spelled differently keeps the feed; another one does not.
		setURL := func(url string) {
			if _, err := e.be.UpdateRepoUpstream(ctx, "combine", UpdateUpstreamRequest{UpstreamURL: &url}); err != nil {
				t.Fatal(err)
			}
		}
		setURL("https://github.com/work-fort/combine.git")
		if got := feedID(); got != second {
			t.Errorf("same upstream respelled: feed_id %q, was %q", got, second)
		}
		setURL("https://github.com/work-fort/other")
		if got := feedID(); got == second || got == "" {
			t.Errorf("other upstream: feed_id %q, was %q", got, second)
		}
	})
}

func TestUpstreamEvents_ConcurrentReadersSeeNoGaps(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		ctx, repoID := t.Context(), e.repo().ID
		const writers, each = 4, 25
		var wg sync.WaitGroup
		for w := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < each; {
					feed, err := st.EnsureUpstreamFeed(ctx, repoID)
					if err != nil {
						t.Error(err)
						return
					}
					err = st.CommitUpstreamPoll(ctx, &domain.UpstreamPollCommit{
						Feed: feed, State: &domain.UpstreamPollState{Source: "s"}, RecordedAt: time.Now(),
						Events: []*domain.UpstreamEvent{{ID: fmt.Sprintf("%d:%d", w, i)}, {ID: fmt.Sprintf("%d:%d:b", w, i)}},
					})
					if errors.Is(err, domain.ErrUpstreamFeedChanged) {
						continue
					}
					if err != nil {
						t.Error(err)
						return
					}
					i++
				}
			}()
		}
		var after int64
		for after < writers*each*2 && !t.Failed() {
			page, err := st.ListUpstreamEvents(ctx, repoID, after, 7)
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range page.Events {
				if after++; ev.Seq != after {
					t.Fatalf("read seq %d, want %d", ev.Seq, after)
				}
			}
		}
		wg.Wait()
	})
}

func TestUpstreamEvents_DeniedSourceDoesNotStopOthers(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		var logs strings.Builder
		e.poller.logger = log.New(&logs)
		e.g.fail["/actions/runs"] = http.StatusForbidden
		e.step(func() {
			e.g.issue(1, "open", -time.Hour)
			e.g.tags["v1"] = "sha"
			e.g.release(9, "v1", -time.Hour)
		}, "issue.opened #1", "release.published v1")
		e.step(func() { e.g.issue(2, "open", 0) }, "issue.opened #2")
		for range 12 {
			e.step(nil)
		}
		s := e.status("workflow_runs")
		if s.Status != "forbidden" || !strings.Contains(s.Error, "not accessible") || !s.LastSuccessAt.IsZero() {
			t.Errorf("workflow_runs status = %+v", s)
		}
		if s := e.status("issues"); s.Status != "ok" || s.Error != "" {
			t.Errorf("issues status = %+v", s)
		}
		if n := strings.Count(logs.String(), "source=workflow_runs"); n != 1 {
			t.Errorf("failure logged %d times:\n%s", n, logs.String())
		}
		delete(e.g.fail, "/actions/runs")
		for range 11 {
			e.step(nil)
		}
		if s := e.status("workflow_runs"); s.Status != "ok" {
			t.Errorf("did not recover: %+v", s)
		}
	})
}

func TestUpstreamEvents_RateLimits(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		budget := func(remaining int) {
			e.g.header["X-RateLimit-Limit"], e.g.header["X-RateLimit-Remaining"] = "5000", strconv.Itoa(remaining)
			e.g.header["X-RateLimit-Reset"] = strconv.FormatInt(e.g.now.Add(30*time.Minute).Unix(), 10)
		}
		for _, tc := range []struct{ remaining, slowdown int }{{4000, 1}, {2000, 2}, {1000, 4}, {400, 10}} {
			e.step(func() { budget(tc.remaining) })
			if got := e.reader().Slowdown(); got != tc.slowdown {
				t.Errorf("remaining %d: slowdown %d, want %d", tc.remaining, got, tc.slowdown)
			}
		}

		// The last 5% are left for the token's other users.
		e.g.update(func() { budget(100) })
		factor, paused := e.poller.pollOnce(t.Context(), e.repo(), 30)
		if len(e.g.requests) != 1 || factor != 10 || paused.Unix() != e.g.now.Add(30*time.Minute).Unix() {
			t.Errorf("exhausted: %d requests, factor %d, paused until %s", len(e.g.requests), factor, paused)
		}
		if s := e.status("pull_requests"); s.Status != "rate_limited" {
			t.Errorf("status = %+v", s)
		}
		e.g.update(nil)
		_, _ = e.poller.pollOnce(t.Context(), e.repo(), 30)
		if len(e.g.requests) != 0 {
			t.Errorf("made %d requests while paused", len(e.g.requests))
		}

		// Retry-After wins over everything else.
		e.g.update(func() {
			e.g.now = e.g.now.Add(time.Hour)
			budget(4000)
			e.g.header["Retry-After"] = "120"
			e.g.fail["/issues"] = http.StatusForbidden
		})
		if _, paused = e.poller.pollOnce(t.Context(), e.repo(), 30); !paused.Equal(e.g.clock().Add(2 * time.Minute)) {
			t.Errorf("Retry-After: paused until %s, now %s", paused, e.g.clock())
		}
		if s := e.status("issues"); s.Status != "rate_limited" {
			t.Errorf("status = %+v", s)
		}
	})
}

func TestUpstreamEvents_TokenStaysOnAllowedHost(t *testing.T) {
	st, err := infra.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := newPollEnv(t, st)

	var hits int
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer other.Close()
	e.g.redirect = other.URL
	e.step(nil)
	if s := e.status("issues"); hits != 0 || s.Status != "error" || !strings.Contains(s.Error, "another host") {
		t.Errorf("redirect: %d hits on the other host, status %+v", hits, s)
	}
	for _, s := range []string{"issues", "workflow_runs"} {
		if strings.Contains(e.status(s).Error, fakeToken) {
			t.Errorf("%s status leaks the token", s)
		}
	}

	for url, allowed := range map[string][]string{
		other.URL:                 {"github.com"},
		"https://api.github.com":  {"git.example.com"},
		"https://api.github.com/": {},
		"http://127.0.0.1:1":      {"127.0.0.1"},
	} {
		cfg := e.be.cfg
		cfg.ForgeAdapters, cfg.UpstreamAllowedHosts = githubAdapter(url), allowed
		_, err := New(t.Context(), st, cfg, log.New(io.Discard)).NewUpstreamPoller()
		if (err == nil) != (len(allowed) == 0) {
			t.Errorf("API %s with allowed hosts %v: err = %v", url, allowed, err)
		}
	}

	// Private addresses are refused at dial time unless explicitly allowed.
	e.g.redirect = ""
	e.be.cfg.UpstreamAllowPrivate = false
	e.restart()
	e.be.cfg.UpstreamAllowPrivate = true // only the dialer is under test
	e.step(nil)
	if s := e.status("issues"); len(e.g.requests) != 0 || !strings.Contains(s.Error, "blocked connection") {
		t.Errorf("private address: %d requests, status %+v", len(e.g.requests), s)
	}
}

func TestUpstreamEvents_SettingsAndOptIn(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		ctx := t.Context()
		if err := e.be.SetUpstreamEventSettings(ctx, domain.SettingActor{Name: "test"}, UpstreamEventSettings{PollInterval: time.Minute, RetentionDays: 30}); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []UpstreamEventSettings{{PollInterval: time.Second}, {PollInterval: -time.Minute}, {RetentionDays: -1}} {
			if err := e.be.SetUpstreamEventSettings(ctx, domain.SettingActor{Name: "test"}, bad); !errors.Is(err, ErrInvalidSetting) {
				t.Errorf("%+v accepted: %v", bad, err)
			}
		}
		if s, err := e.be.UpstreamEventSettings(ctx); err != nil || s.PollInterval != time.Minute || s.RetentionDays != 30 {
			t.Errorf("settings = %+v, %v", s, err)
		}

		// Off by default.
		plain := &domain.Repo{Name: "plain", UpstreamURL: "https://github.com/" + fakeRepo}
		if err := st.CreateRepo(ctx, plain); err != nil {
			t.Fatal(err)
		}
		plain, err := st.GetRepoByName(ctx, "plain")
		if err != nil || plain.UpstreamEvents || plain.UpstreamReleaseWorkflow != "Release" {
			t.Fatalf("new repo = %+v, %v", plain, err)
		}
		e.g.update(nil)
		if err := e.poller.PollRepo(ctx, plain, 30); err != nil || len(e.g.requests) != 0 {
			t.Errorf("polled a repo that did not opt in: %v, %v", e.g.requests, err)
		}

		on, other := true, "https://git.example.com/a/b"
		e.be.cfg.UpstreamAllowedHosts = append(e.be.cfg.UpstreamAllowedHosts, "git.example.com")
		_, err = e.be.UpdateRepoUpstream(ctx, "plain", UpdateUpstreamRequest{UpstreamURL: &other, UpstreamEvents: &on})
		if !errors.Is(err, ErrUpstreamValidation) {
			t.Errorf("events accepted for %s: %v", other, err)
		}
	})
}

func TestUpstreamPoller_Run(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		if err := e.be.SetUpstreamEventSettings(t.Context(), domain.SettingActor{Name: "test"}, UpstreamEventSettings{PollInterval: 0, RetentionDays: 30}); err != nil {
			t.Fatal(err)
		}
		e.g.update(func() { e.g.issue(1, "open", -time.Hour) })
		e.poller.tick = 5 * time.Millisecond
		e.poller.jitter = func() float64 { return 0 }
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); e.poller.Run(ctx) }()
		defer func() { cancel(); <-done }()

		requests := func() int {
			e.g.mu.Lock()
			defer e.g.mu.Unlock()
			return len(e.g.requests)
		}
		time.Sleep(100 * time.Millisecond)
		if n := requests(); n != 0 {
			t.Fatalf("%d requests while polling is disabled", n)
		}
		// Enabling it needs no restart.
		if err := e.be.SetUpstreamEventSettings(t.Context(), domain.SettingActor{Name: "test"}, UpstreamEventSettings{PollInterval: time.Minute, RetentionDays: 30}); err != nil {
			t.Fatal(err)
		}
		waitEvents := func(want string) {
			t.Helper()
			for range 500 {
				if got := e.unread(); len(got) > 0 {
					e.want(got, want)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatalf("no %s event", want)
		}
		waitEvents("issue.opened #1")
		time.Sleep(100 * time.Millisecond) // let the first poll finish
		e.g.update(func() { e.g.issue(2, "open", 0) })
		waitEvents("issue.opened #2")

		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("poller did not stop")
		}
	})
}

// A changed setting applies at once, not at the next tick.
func TestUpstreamPoller_Wake(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.g.update(func() { e.g.issue(1, "open", -time.Hour) })
		e.poller.tick = time.Hour
		e.poller.jitter = func() float64 { return 0 }
		// Saving a value that is already stored wakes nobody, and on Postgres an
		// earlier test may have stored the ones below.
		if err := e.be.SetUpstreamEventSettings(t.Context(), domain.SettingActor{Name: "test"}, UpstreamEventSettings{PollInterval: 2 * time.Minute, RetentionDays: 30}); err != nil {
			t.Fatal(err)
		}
		e.be.Settings().OnChange(e.poller.Wake)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); e.poller.Run(ctx) }()
		defer func() { cancel(); <-done }()

		if err := e.be.SetUpstreamEventSettings(t.Context(), domain.SettingActor{Name: "test"}, UpstreamEventSettings{PollInterval: time.Minute, RetentionDays: 30}); err != nil {
			t.Fatal(err)
		}
		for range 500 {
			if len(e.unread()) > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the change did not start a poll")
	})
}

// The ref format setting applies to repositories created after the change.
func TestRefFormatSetting(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		dir := t.TempDir()
		be := New(t.Context(), st, BackendConfig{Ports: testports.New(dir)}, log.New(io.Discard))
		for _, format := range []string{"files", "reftable"} {
			if err := be.Settings().Set(t.Context(), domain.SettingActor{Name: "test"}, map[string]string{domain.SettingGitRefFormat: format}); err != nil {
				t.Fatal(err)
			}
			if _, err := be.CreateRepository(t.Context(), format, nil, domain.RepoOptions{}); err != nil {
				t.Fatal(err)
			}
			r, err := be.OpenRepo(format)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := r.(*git.Repository).RefFormat(t.Context()); err != nil || got != format {
				t.Errorf("new repository uses %q, %v; want %q", got, err, format)
			}
		}
	})
}

func TestGitHubRepoFromURL(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/Work-Fort/Combine.git": "Work-Fort/Combine",
		"https://GitHub.com/a/b/":                  "a/b",
		"git@github.com:a/b.git":                   "a/b",
		"ssh://git@github.com/a/b.git":             "a/b",
		"https://github.com/a":                     "",
		"https://github.com/a/b/c":                 "",
		"https://github.com/../b":                  "",
		"https://github.com/a/b%3Fx":               "",
		"https://github.com.evil.example/a/b":      "",
		"https://evil.example/github.com/a/b":      "",
		"https://github.com:8443/a/b":              "",
		"":                                         "",
	} {
		ref, ok := domain.ForgeRepoFromURL(url)
		got := ""
		if ok {
			got = ref.Owner + "/" + ref.Name
		}
		if got != want {
			t.Errorf("ForgeRepoFromURL(%q) = %q, want %q", url, got, want)
		}
	}
}

// Every pull request event names the branch the pull request merges into, so
// that readers can tell a merge into the default branch from any other.
func TestUpstreamEvents_PullRequestTargetBranch(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		check := func(events []*domain.UpstreamEvent, want string) {
			t.Helper()
			for _, ev := range events {
				if ev.TargetBranch != want || ev.Type == "pull_request" && ev.Branch != "feat" {
					t.Errorf("%s.%s: target branch %q (branch %q), want %q", ev.Type, ev.Action, ev.TargetBranch, ev.Branch, want)
				}
			}
		}
		check(e.step(func() { e.g.issue(1, "open", 0) }, "issue.opened #1"), "")

		var pr obj
		check(e.step(func() {
			pr = e.g.pull(7, "sha-a", 0)
			pr["base"].(obj)["ref"] = "release/1.x"
		}, "pull_request.opened #7"), "release/1.x")
		check(e.step(func() { pr["head"].(obj)["sha"], pr["updated_at"] = "sha-b", e.g.ts(0) }, "pull_request.updated #7"), "release/1.x")
		check(e.step(func() {
			pr["state"], pr["closed_at"], pr["updated_at"] = "closed", e.g.ts(0), e.g.ts(0)
		}, "pull_request.closed #7"), "release/1.x")
		check(e.step(func() { pr["state"], pr["closed_at"], pr["updated_at"] = "open", nil, e.g.ts(0) }, "pull_request.reopened #7"), "release/1.x")
		check(e.step(func() {
			pr["state"], pr["closed_at"], pr["merged_at"], pr["updated_at"] = "closed", e.g.ts(0), e.g.ts(0), e.g.ts(0)
		}, "pull_request.merged #7"), "release/1.x")

		check(e.step(func() {
			p := e.g.pull(8, "sha-c", 0)
			p["state"], p["closed_at"], p["merged_at"] = "closed", e.g.ts(0), e.g.ts(0)
		}, "pull_request.opened #8", "pull_request.merged #8"), "master")
	})
}

// A repository whose provider has no adapter is refused, not polled or read
// through another one.
func TestUnknownForgeProviderRefused(t *testing.T) {
	st, err := infra.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := newPollEnv(t, st)
	e.be.cfg.ForgeAdapters = map[string]domain.ForgeAdapter{"other": github.Adapter{APIURL: e.g.srv.URL, NewTransport: outbound.NewTransport}}
	e.restart()
	if err := e.pollErr(); !errors.Is(err, ErrUpstreamValidation) {
		t.Errorf("poll = %v, want ErrUpstreamValidation", err)
	}
	if _, err := e.be.ForgeLive(t.Context(), "combine"); !errors.Is(err, ErrUpstreamValidation) {
		t.Errorf("forge = %v, want ErrUpstreamValidation", err)
	}
	if len(e.g.requests) != 0 {
		t.Errorf("requests = %v, want none", e.g.requests)
	}
}
