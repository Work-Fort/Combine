package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/revisions"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/tests/testgit"
)

// revisionServer serves the real routes, service and policy.
type revisionServer struct {
	*testing.T
	st       domain.Store
	routes   http.Handler
	ctx      context.Context
	revision int64
}

func newRevisionServer(t *testing.T, st domain.Store, repos revisions.Repos, reader domain.RevisionReader, lim domain.RevisionLimits) *revisionServer {
	t.Helper()
	ctx := domain.WithStoreContext(t.Context(), st)
	ctx = revisions.WithContext(ctx, revisions.New(revisions.Config{Repos: repos, Git: reader, Authorize: RevisionAccess, Limits: lim, Timeout: 20 * time.Second}))
	return &revisionServer{T: t, st: st, ctx: ctx, routes: newRoutes(ctx, NewHTTPAuth(HTTPAuthOptions{OIDCValidator: callerToken{}, Store: st}), nil)}
}

// grant replaces the policy with grants of caller, such as repo:read:team/app.
func (s *revisionServer) grant(caller string, grants ...string) {
	s.Helper()
	var rules []string
	for _, g := range grants {
		i := strings.LastIndex(g, ":")
		rules = append(rules, fmt.Sprintf(`{"repo": %q, "principals": [%q], "capabilities": [%q]}`, g[i+1:], caller, g[:i]))
	}
	p, err := policy.Parse([]byte(`{"combine": [` + strings.Join(rules, ",") + `]}`))
	if err == nil {
		_, err = policy.Save(s.Context(), s.st, p, s.revision, "t", "")
	}
	if err != nil {
		s.Fatal(err)
	}
	s.revision++
}

func (s *revisionServer) get(caller, path string) *httptest.ResponseRecorder {
	s.Helper()
	r := httptest.NewRequestWithContext(s.Context(), http.MethodGet, path, nil)
	if caller != "" {
		r.Header.Set("Authorization", "Bearer "+caller)
	}
	rec := httptest.NewRecorder()
	// A provider keeps the policy for a while, and a test changes it between calls.
	s.routes.ServeHTTP(rec, r.WithContext(policy.WithProviderContext(s.ctx, policy.NewProvider(s.st, nil, policy.Bootstrap{}))))
	if got := rec.Header().Values("Cache-Control"); len(got) != 1 || got[0] != "private, no-store" {
		s.Errorf("%s: %d with Cache-Control %q", path, rec.Code, got)
	}
	return rec
}

func (s *revisionServer) read(path string, m proto.Message) {
	s.Helper()
	rec := s.get("alice", path)
	if rec.Code != http.StatusOK {
		s.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	if err := protojson.Unmarshal(rec.Body.Bytes(), m); err != nil {
		s.Fatal(err)
	}
}

func (s *revisionServer) refused(what, caller, path string, status int, code string) {
	s.Helper()
	rec := s.get(caller, path)
	var e struct{ Code string }
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || rec.Code != status || e.Code != code {
		s.Errorf("%s: %d %s, want %d %s", what, rec.Code, rec.Body, status, code)
	}
}

// countingReader counts what isn't answered from the cache.
type countingReader struct {
	domain.RevisionReader
	checks, reads int
	// during runs while an object is read.
	during func()
}

func (r *countingReader) CheckReachable(ctx context.Context, repo, commit string) error {
	r.checks++
	return r.RevisionReader.CheckReachable(ctx, repo, commit)
}

func (r *countingReader) read() {
	r.reads++
	if r.during != nil {
		r.during()
	}
}

func (r *countingReader) ReadTree(ctx context.Context, repo, commit, dir string, skip, n int, lim domain.RevisionLimits) (*domain.RevisionTreePage, error) {
	r.read()
	return r.RevisionReader.ReadTree(ctx, repo, commit, dir, skip, n, lim)
}

func (r *countingReader) ReadFile(ctx context.Context, repo, commit, path string, offset int64, maxBytes int, lim domain.RevisionLimits) (*domain.RevisionFileWindow, error) {
	r.read()
	return r.RevisionReader.ReadFile(ctx, repo, commit, path, offset, maxBytes, lim)
}

func (r *countingReader) StreamFile(ctx context.Context, repo, commit, path string, lim domain.RevisionLimits, send func(domain.RevisionFile) error) error {
	r.read()
	return r.RevisionReader.StreamFile(ctx, repo, commit, path, lim, send)
}

func (r *countingReader) Search(ctx context.Context, repo, commit string, q domain.RevisionSearch, after domain.RevisionCursor, n int, lim domain.RevisionLimits) (*domain.RevisionSearchPage, error) {
	r.read()
	return r.RevisionReader.Search(ctx, repo, commit, q, after, n, lim)
}

// revisionApp is a server with the repository team/sub/repo, which alice may read.
type revisionApp struct {
	*revisionServer
	git    *testgit.Repo
	reader *countingReader
	// id is the repository's, and head the commit of its branch main.
	id, head, tree string
}

const revisionRepoName = "team/sub/repo"

func newRevisionApp(t *testing.T) *revisionApp {
	t.Helper()
	repos := git.NewRepositories(t.TempDir())
	st := openTestStore(t)
	a := &revisionApp{git: testgit.New(t, repos.Path(revisionRepoName)), reader: &countingReader{RevisionReader: git.Revisions{Repos: repos}}}
	a.revisionServer = newRevisionServer(t, st, st, a.reader, domain.DefaultRevisionLimits())
	a.create()
	hello := a.git.Blob("hello\n")
	docs := a.git.Tree(testgit.Entry{Mode: "100644", Name: "a", ID: hello}, testgit.Entry{Mode: "100644", Name: "b", ID: hello}, testgit.Entry{Mode: "100644", Name: "c", ID: hello})
	a.tree = a.git.Tree(
		testgit.Entry{Mode: "100644", Name: "README.md", ID: hello},
		testgit.Entry{Mode: "100644", Name: "a\\b", ID: hello},
		testgit.Entry{Mode: "100644", Name: "caf\xe9", ID: hello},
		testgit.Entry{Mode: "040000", Name: "docs", ID: docs},
		testgit.Entry{Mode: "040000", Name: "more", ID: docs},
	)
	a.head = a.git.Commit(a.tree, "one")
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head})
	a.grant("alice", "repo:read:"+revisionRepoName)
	return a
}

// create adds the repository to the store, as a new one.
func (a *revisionApp) create() {
	a.Helper()
	if err := a.st.CreateRepo(a.Context(), &domain.Repo{Name: revisionRepoName, Private: true}); err != nil {
		a.Fatal(err)
	}
	repo, err := a.st.GetRepoByName(a.Context(), revisionRepoName)
	if err != nil {
		a.Fatal(err)
	}
	a.id = strconv.FormatInt(repo.ID, 10)
}

func (a *revisionApp) recreate() {
	a.Helper()
	if err := a.st.DeleteRepoByName(a.Context(), revisionRepoName); err != nil {
		a.Fatal(err)
	}
	a.create()
}

// url returns the path of an operation on a commit; more are other parameters.
func (a *revisionApp) url(op, commit string, more ...string) string {
	return "/api/v1/repos/" + revisionRepoName + "/revisions/" + commit + "/" + op + "?" + strings.Join(append([]string{"repo_id=" + a.id}, more...), "&")
}

func (a *revisionApp) file(more ...string) string { return a.url("file", a.head, more...) }

func TestRevisionReadDeniedAfterRevocationOnCacheHit(t *testing.T) {
	for name, revoke := range map[string]struct {
		do     func(a *revisionApp)
		status int
		code   string
	}{
		"no grant":                    {func(a *revisionApp) { a.grant("alice") }, http.StatusNotFound, "not_found"},
		"only another right":          {func(a *revisionApp) { a.grant("alice", "pr:read:"+revisionRepoName) }, http.StatusForbidden, "forbidden"},
		"branch rewritten":            {func(a *revisionApp) { a.git.SetRefs(map[string]string{"refs/heads/main": a.git.Commit(a.tree, "new")}) }, http.StatusNotFound, "revision_not_found"},
		"repository deleted":          {func(a *revisionApp) { _ = a.st.DeleteRepoByName(a.Context(), revisionRepoName) }, http.StatusNotFound, "not_found"},
		"repository with its name":    {func(a *revisionApp) { id := a.id; a.recreate(); a.id = id }, http.StatusNotFound, "not_found"},
		"grant of another repository": {func(a *revisionApp) { a.grant("alice", "repo:read:team/sub") }, http.StatusNotFound, "not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newRevisionApp(t)
			paths := []string{a.file("path=README.md"), a.url("tree", a.head, "path=docs", "limit=2")}
			for _, p := range paths {
				first, again := a.get("alice", p), a.get("alice", p)
				if first.Code != http.StatusOK || first.Body.String() != again.Body.String() {
					t.Fatalf("%d %s, then %d %s", first.Code, first.Body, again.Code, again.Body)
				}
				a.refused("another caller", "bob", p, http.StatusNotFound, "not_found")
				a.refused("nobody", "", p, http.StatusUnauthorized, "unauthenticated")
			}
			if a.reader.reads != 2 || a.reader.checks != 4 {
				t.Fatalf("%d reads and %d checks: the second calls didn't hit the cache, or weren't checked", a.reader.reads, a.reader.checks)
			}
			revoke.do(a)
			for _, p := range paths {
				a.refused("after", "alice", p, revoke.status, revoke.code)
			}
			if a.reader.reads != 2 {
				t.Errorf("a refused call read objects")
			}
		})
	}
}

func TestRevisionReadRejectsUnreachableCommit(t *testing.T) {
	a := newRevisionApp(t)
	old := a.head
	secret := a.git.Commit(a.tree, "secret", old)
	next := a.git.Commit(a.tree, "next", old)
	a.git.SetRefs(map[string]string{
		"refs/heads/main": next, "refs/remotes/upstream/heads/private": secret, "refs/workfort/imports/i": secret,
	})
	for _, op := range []string{"tree", "file"} {
		if rec := a.get("alice", a.url(op, old, "path="+map[string]string{"tree": "docs", "file": "README.md"}[op])); rec.Code != http.StatusOK {
			t.Errorf("%s of a parent: %d %s", op, rec.Code, rec.Body)
		}
	}
	missing := strings.Repeat("ab", 20)
	for _, path := range []string{"README.md", "docs", "nope"} {
		for op, u := range map[string]func(string) string{
			"resolve": func(id string) string { return "/api/v1/repos/" + revisionRepoName + "/revisions/resolve?ref=" + id },
			"tree":    func(id string) string { return a.url("tree", id, "path="+path) },
			"file":    func(id string) string { return a.url("file", id, "path="+path) },
		} {
			want := a.get("alice", u(missing))
			if want.Code != http.StatusNotFound || !strings.Contains(want.Body.String(), `"revision_not_found"`) {
				t.Errorf("%s of a missing commit: %d %s", op, want.Code, want.Body)
			}
			for name, id := range map[string]string{
				"hidden": secret, "dangling": a.git.Commit(a.tree, "dangling"), "tree": a.tree, "file": a.git.Blob("hello\n"),
				"tag": a.git.Tag("t", "commit", old),
			} {
				got := a.get("alice", u(id))
				if got.Code != want.Code || got.Body.String() != want.Body.String() || fmt.Sprint(got.Header()) != fmt.Sprint(want.Header()) {
					t.Errorf("%s of %s: %d %s, but a missing one is %d %s", op, name, got.Code, got.Body, want.Code, want.Body)
				}
			}
		}
	}
}

func TestRevisionReadQueryIsStrict(t *testing.T) {
	a := newRevisionApp(t)
	for _, q := range []string{
		"path=&path_bytes=UkVBRE1FLm1k", "path=README.md&path_bytes=", "path=&path_bytes=", "path=README.md&path_bytes=UkVBRE1FLm1k",
		"path_bytes=UkVB%0ARE1FLm1k", "path_bytes=UkVB%0DRE1FLm1k", "path_bytes=UkVBRE1FLm1k%0A", "path_bytes=UkVBRE1FLm1k%3D",
		"path_bytes=YR", // spare bits
		"", "path=", "path_bytes=", "path=%FF", "path=README.md;x", "path=%zz", "path=README.md&offset_bytes=%2B1", "path=README.md&offset_bytes=-0",
		"path=README.md&max_bytes=0x10",
	} {
		a.refused(q, "alice", a.file(q), http.StatusBadRequest, "invalid_request")
	}
	for _, q := range []string{"path=&path_bytes=ZG9jcw", "path=docs&path_bytes=", "path_bytes=ZG9j%0Acw"} {
		a.refused(q, "alice", a.url("tree", a.head, q), http.StatusBadRequest, "invalid_request")
	}
	if a.reader.checks+a.reader.reads != 0 {
		t.Error("Git was asked for a request that is invalid")
	}
	for _, q := range []string{"path=README.md", "path_bytes=UkVBRE1FLm1k"} {
		var f combinev1.ReadRevisionFileResponse
		if a.read(a.file(q), &f); string(f.GetContent()) != "hello\n" || string(f.GetPathBytes()) != "README.md" {
			t.Errorf("%s: %v", q, &f)
		}
	}
}

func TestRevisionReadPinsTheRepository(t *testing.T) {
	a := newRevisionApp(t)
	old := a.id
	pinned := []string{a.file("path=README.md"), a.url("tree", a.head)}
	a.recreate()
	if a.id == old {
		t.Fatal("the new repository has the ID of the old one")
	}
	for _, p := range pinned {
		a.refused("the old ID", "alice", p, http.StatusNotFound, "not_found")
	}
	var f combinev1.ReadRevisionFileResponse
	a.read(a.file("path=README.md"), &f)

	// Another repository takes the name while Git reads.
	a.reader.during = a.recreate
	for _, p := range []string{a.file("path=docs/a"), a.url("tree", a.head, "path=docs")} {
		a.refused("replaced during the call", "alice", strings.Replace(p, "repo_id="+old, "repo_id="+a.id, 1), http.StatusNotFound, "not_found")
		a.reader.during = nil
	}
}

// The vectors have the bindings; here a token is changed and used without access.
func TestRevisionReadCursorIsNoAuthority(t *testing.T) {
	a := newRevisionApp(t)
	list := func(commit, dir, token string) string {
		return a.url("tree", commit, "limit=1", "path="+dir, "page_token="+token)
	}
	var page combinev1.ListRevisionTreeResponse
	a.read(list(a.head, "docs", ""), &page)
	token := page.GetNextPageToken()
	page.Reset()
	a.read(list(a.head, "docs", token), &page)
	if len(page.GetEntries()) != 1 || page.GetEntries()[0].GetPath() != "docs/b" || page.GetNextPageToken() == "" {
		t.Errorf("the second page: %v", &page)
	}
	// The same tree elsewhere has another token.
	a.refused("another directory", "alice", list(a.head, "more", token), http.StatusBadRequest, "invalid_request")
	other := a.git.Commit(a.tree, "same tree")
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head, "refs/heads/other": other})
	a.refused("another commit", "alice", list(other, "docs", token), http.StatusBadRequest, "invalid_request")
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		raw[i] ^= 1
		a.refused("a changed token", "alice", list(a.head, "docs", base64.RawURLEncoding.EncodeToString(raw)), http.StatusBadRequest, "invalid_request")
		raw[i] ^= 1
	}
	a.refused("a line break", "alice", list(a.head, "docs", token[:4]+"%0A"+token[4:]), http.StatusBadRequest, "invalid_request")

	a.refused("another caller", "bob", list(a.head, "docs", token), http.StatusNotFound, "not_found")
	a.refused("nobody", "", list(a.head, "docs", token), http.StatusUnauthorized, "unauthenticated")
	a.git.SetRefs(map[string]string{"refs/heads/other": other})
	a.refused("unreachable", "alice", list(a.head, "docs", token), http.StatusNotFound, "revision_not_found")
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head})
	a.recreate()
	a.refused("another repository", "alice", list(a.head, "docs", token), http.StatusBadRequest, "invalid_request")
	a.grant("alice")
	a.refused("revoked", "alice", list(a.head, "docs", token), http.StatusNotFound, "not_found")
}

// Every entry can be asked for again by its bytes.
func TestRevisionReadLosslessNames(t *testing.T) {
	a := newRevisionApp(t)
	var page combinev1.ListRevisionTreeResponse
	a.read(a.url("tree", a.head), &page)
	names := map[string]string{}
	for _, e := range page.GetEntries() {
		names[string(e.GetNameBytes())] = e.GetName()
		op := "file"
		if e.GetKind() == combinev1.RevisionTreeEntryKind_REVISION_TREE_ENTRY_KIND_DIRECTORY {
			op = "tree"
		}
		if rec := a.get("alice", a.url(op, a.head, "path_bytes="+base64.RawURLEncoding.EncodeToString(e.GetPathBytes()))); rec.Code != http.StatusOK {
			t.Errorf("%q: %d %s", e.GetPathBytes(), rec.Code, rec.Body)
		}
	}
	if names["a\\b"] != "a\\b" || names["caf\xe9"] != "caf\uFFFD" {
		t.Errorf("names = %q", names)
	}
	a.refused("the display name", "alice", a.file("path="+url.QueryEscape("caf\uFFFD")), http.StatusNotFound, "path_not_found")
	a.refused("a slash", "alice", a.file("path=a/b"), http.StatusNotFound, "path_not_found")
}

func TestRevisionReadWindowsAreBounded(t *testing.T) {
	a := newRevisionApp(t)
	const size, id = 1 << 40, "00000000000000000000000000000000000000b1"
	a.git.CutBlob(id, size, "") // reading any of it fails
	a.head = a.git.Commit(a.git.Tree(testgit.Entry{Mode: "100644", Name: "README.md", ID: a.git.Blob("hello\n")}, testgit.Entry{Mode: "100644", Name: "huge", ID: id}), "huge")
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head})
	var end combinev1.ReadRevisionFileResponse
	a.read(a.file("path=README.md", "offset_bytes=6"), &end)
	if len(end.GetContent()) != 0 || !end.GetEof() || end.GetTotalSizeBytes() != 6 {
		t.Errorf("at the end: %v", &end)
	}
	a.refused("beyond the end", "alice", a.file("path=README.md", "offset_bytes=7"), http.StatusBadRequest, "invalid_request")
	a.refused("far", "alice", a.file("path=huge", "offset_bytes=1099511627775", "max_bytes=1"), http.StatusRequestEntityTooLarge, "limit_exceeded")
	a.refused("one byte too far", "alice", a.file("path=huge", "offset_bytes=16777216", "max_bytes=1"), http.StatusRequestEntityTooLarge, "limit_exceeded")
}

// The name of a repository may have slashes, and the routes with such names are greedy.
func TestRevisionReadRoutesComeBeforeGreedyOnes(t *testing.T) {
	a := newRevisionApp(t)
	var rev combinev1.ResolveRevisionResponse
	a.read("/api/v1/repos/"+revisionRepoName+"/revisions/resolve?ref=main", &rev)
	want := &combinev1.ResolveRevisionResponse{RepoId: a.id, Repo: revisionRepoName, Ref: "refs/heads/main", CommitSha: a.head, TreeSha: a.tree}
	if !proto.Equal(&rev, want) {
		t.Errorf("got %v, want %v", &rev, want)
	}
	a.refused("a ref instead of a commit", "alice", a.url("tree", "main"), http.StatusBadRequest, "invalid_request")
}

type failingReader struct {
	domain.RevisionReader
	err error
}

func (r failingReader) CheckReachable(context.Context, string, string) error { return r.err }

func TestRevisionReadFaults(t *testing.T) {
	a := newRevisionApp(t)
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		context.DeadlineExceeded:              {http.StatusGatewayTimeout, "timeout"},
		errors.New("rev-list: /srv/secret/x"): {http.StatusInternalServerError, "internal"},
	} {
		s := newRevisionServer(t, a.st, a.st, failingReader{err: err}, domain.DefaultRevisionLimits())
		s.refused(err.Error(), "alice", a.file("path=README.md"), want.status, want.code)
		if body := s.get("alice", a.file("path=README.md")).Body.String(); strings.Contains(body, "secret") {
			t.Errorf("the answer has the error: %s", body)
		}
	}
}
