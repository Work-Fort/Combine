package web

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testgit"
)

func (a *revisionApp) search(more ...string) string { return a.url("search", a.head, more...) }

func (a *revisionApp) found(more ...string) *combinev1.SearchRevisionResponse {
	a.Helper()
	var page combinev1.SearchRevisionResponse
	a.read(a.search(more...), &page)
	return &page
}

func TestRevisionSearchAnswers(t *testing.T) {
	a := newRevisionApp(t)
	match := func(path, raw string) *combinev1.RevisionSearchMatch {
		return &combinev1.RevisionSearchMatch{Path: path, PathBytes: []byte(raw), LineNumber: 1, Line: "hello"}
	}
	for _, c := range []struct {
		params []string
		want   []*combinev1.RevisionSearchMatch
	}{
		{[]string{"query=HELLO", "path_prefix=docs/"}, []*combinev1.RevisionSearchMatch{match("docs/a", "docs/a"), match("docs/b", "docs/b"), match("docs/c", "docs/c")}},
		{[]string{"query=ell", "path_prefix=caf", "case_sensitive=true"}, []*combinev1.RevisionSearchMatch{match("caf\uFFFD", "caf\xe9")}},
		{[]string{"query=ELL", "path_prefix=caf", "case_sensitive=false"}, []*combinev1.RevisionSearchMatch{match("caf\uFFFD", "caf\xe9")}},
		{[]string{"query=HELLO", "case_sensitive=true"}, nil},
		{[]string{"query=h.llo"}, nil},
	} {
		want := &combinev1.SearchRevisionResponse{RepoId: a.id, CommitSha: a.head, Matches: c.want}
		if got := a.found(c.params...); !proto.Equal(got, want) {
			t.Errorf("%v: %v, want %v", c.params, got, want)
		}
	}
}

func TestRevisionSearchTruncatedIsNotZeroMatches(t *testing.T) {
	a := newRevisionApp(t)
	lim := domain.DefaultRevisionLimits()
	lim.SearchFiles = 2
	capped := newRevisionServer(t, a.st, a.st, a.reader, lim)
	none := a.found("query=nope")
	if len(none.GetMatches()) != 0 || none.GetTruncated() || none.GetNextPageToken() != "" {
		t.Errorf("no matches: %v", none)
	}
	var page combinev1.SearchRevisionResponse
	capped.read(a.search("query=nope"), &page)
	if len(page.GetMatches()) != 0 || !page.GetTruncated() || page.GetNextPageToken() == "" {
		t.Errorf("a partial search: %v", &page)
	}
	// Just more pages are not truncated.
	if more := a.found("query=hello", "limit=1"); len(more.GetMatches()) != 1 || more.GetTruncated() || more.GetNextPageToken() == "" {
		t.Errorf("the first page: %v", more)
	}
	// A binary file is left out, a large one is missing.
	a.head = a.git.Commit(a.git.Tree(testgit.Entry{Mode: "100644", Name: "bin", ID: a.git.Blob("hello\x00")}), "binary")
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head})
	if got := a.found("query=hello"); len(got.GetMatches()) != 0 || got.GetTruncated() {
		t.Errorf("a binary file: %v", got)
	}
	a.head = a.git.Commit(a.git.Tree(testgit.Entry{Mode: "100644", Name: "large", ID: a.git.Blob(strings.Repeat("hello\n", 1<<18))}), "large")
	a.git.SetRefs(map[string]string{"refs/heads/main": a.head})
	if got := a.found("query=hello"); len(got.GetMatches()) != 0 || !got.GetTruncated() {
		t.Errorf("a large file: %v", got)
	}
}

func TestRevisionSearchQueryIsStrict(t *testing.T) {
	a := newRevisionApp(t)
	for _, q := range []string{
		"", "query=", "query=%FF", "query=a%0Ab", "query=a%00", "query=" + strings.Repeat("a", domain.MaxRevisionQuery+1), "query=a&query=b",
		"query=a&path=docs", "query=a&regexp=true", "query=a&case_sensitive=1", "query=a&case_sensitive=TRUE", "query=a&limit=-1", "query=a&limit=x",
		"query=a&path_prefix=/docs", "query=a&path_prefix=../x", "query=a&path_prefix=%FF",
	} {
		a.refused(q, "alice", a.search(q), http.StatusBadRequest, "invalid_request")
	}
	a.refused("no repo_id", "alice", strings.Replace(a.search("query=a"), "repo_id="+a.id+"&", "", 1), http.StatusBadRequest, "invalid_request")
	a.refused("a branch", "alice", a.url("search", "main", "query=a"), http.StatusBadRequest, "invalid_request")
	if a.reader.checks+a.reader.reads != 0 {
		t.Error("Git was asked for a request that is invalid")
	}
}

func TestRevisionSearchCursor(t *testing.T) {
	a := newRevisionApp(t)
	first := a.found("query=hello", "path_prefix=docs/", "limit=1")
	token := first.GetNextPageToken()
	next := func(more ...string) string { return a.search(append(more, "page_token="+token)...) }

	paths, last := []string{first.GetMatches()[0].GetPath()}, token
	for last != "" && len(paths) < 10 {
		// The limit may differ per page.
		page := a.found("query=hello", "path_prefix=docs/", "limit=2", "page_token="+last, "case_sensitive=false")
		for _, m := range page.GetMatches() {
			paths = append(paths, m.GetPath())
		}
		last = page.GetNextPageToken()
	}
	if got := strings.Join(paths, " "); got != "docs/a docs/b docs/c" {
		t.Errorf("all pages: %s", got)
	}

	for what, more := range map[string][]string{
		"another text":   {"query=hell", "path_prefix=docs/"},
		"another case":   {"query=Hello", "path_prefix=docs/"},
		"another prefix": {"query=hello", "path_prefix=docs"},
		"no prefix":      {"query=hello"},
		"case counts":    {"query=hello", "path_prefix=docs/", "case_sensitive=true"},
	} {
		a.refused(what, "alice", next(more...), http.StatusBadRequest, "invalid_request")
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	same := []string{"query=hello", "path_prefix=docs/"}
	for i := range raw {
		raw[i] ^= 1
		a.refused("a changed token", "alice", a.search(append(same, "page_token="+base64.RawURLEncoding.EncodeToString(raw))...), http.StatusBadRequest, "invalid_request")
		raw[i] ^= 1
	}
	var tree combinev1.ListRevisionTreeResponse
	a.read(a.url("tree", a.head, "path=docs", "limit=1"), &tree)
	a.refused("a token of a listing", "alice", a.search(append(same, "page_token="+url.QueryEscape(tree.GetNextPageToken()))...), http.StatusBadRequest, "invalid_request")
	a.refused("a token for a listing", "alice", a.url("tree", a.head, "path=docs", "page_token="+token), http.StatusBadRequest, "invalid_request")

	head := a.head
	a.head = a.git.Commit(a.tree, "same tree")
	a.git.SetRefs(map[string]string{"refs/heads/main": head, "refs/heads/other": a.head})
	a.refused("another commit", "alice", next(same...), http.StatusBadRequest, "invalid_request")
	a.head = head
	a.recreate()
	a.refused("another repository", "alice", next(same...), http.StatusBadRequest, "invalid_request")
}

// Every page checks the access again, and a refused one reads nothing.
func TestRevisionSearchDeniedAfterRevocation(t *testing.T) {
	for name, revoke := range map[string]struct {
		do     func(a *revisionApp)
		status int
		code   string
	}{
		"no grant":                 {func(a *revisionApp) { a.grant("alice") }, http.StatusNotFound, "not_found"},
		"only another right":       {func(a *revisionApp) { a.grant("alice", "pr:read:"+revisionRepoName) }, http.StatusForbidden, "forbidden"},
		"branch rewritten":         {func(a *revisionApp) { a.git.SetRefs(map[string]string{"refs/heads/main": a.git.Commit(a.tree, "new")}) }, http.StatusNotFound, "revision_not_found"},
		"only a hidden ref":        {func(a *revisionApp) { a.git.SetRefs(map[string]string{"refs/workfort/imports/i": a.head}) }, http.StatusNotFound, "revision_not_found"},
		"repository deleted":       {func(a *revisionApp) { _ = a.st.DeleteRepoByName(a.Context(), revisionRepoName) }, http.StatusNotFound, "not_found"},
		"repository with its name": {func(a *revisionApp) { id := a.id; a.recreate(); a.id = id }, http.StatusNotFound, "not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newRevisionApp(t)
			first := a.search("query=hello", "limit=1")
			second := a.search("query=hello", "limit=1", "page_token="+a.found("query=hello", "limit=1").GetNextPageToken())
			a.refused("another caller", "bob", second, http.StatusNotFound, "not_found")
			a.refused("nobody", "", second, http.StatusUnauthorized, "unauthenticated")
			if rec := a.get("alice", second); rec.Code != http.StatusOK {
				t.Fatalf("the second page: %d %s", rec.Code, rec.Body)
			}
			reads := a.reader.reads
			revoke.do(a)
			a.refused("the first page", "alice", first, revoke.status, revoke.code)
			a.refused("the second page", "alice", second, revoke.status, revoke.code)
			if a.reader.reads != reads {
				t.Error("a refused call read objects")
			}
		})
	}
}

func TestRevisionSearchWhenTheRepositoryIsReplaced(t *testing.T) {
	a := newRevisionApp(t)
	a.reader.during = a.recreate
	a.refused("replaced during the call", "alice", a.search("query=hello"), http.StatusNotFound, "not_found")
}
