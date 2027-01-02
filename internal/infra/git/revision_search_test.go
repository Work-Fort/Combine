package git

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testgit"
)

// places returns matches as path:line.
func places(page *domain.RevisionSearchPage) []string {
	var out []string
	for _, m := range page.Matches {
		out = append(out, fmt.Sprintf("%s:%d", m.Path, m.Line))
	}
	return out
}

// all follows the cursors to the end, and returns all places and how many pages were
// truncated.
func (r *revisionRepo) all(t *testing.T, q domain.RevisionSearch, n int, lim domain.RevisionLimits) (found []string, pages, truncated int) {
	t.Helper()
	var after domain.RevisionCursor
	for pages = 1; pages < 200; pages++ {
		page, err := r.Search(t.Context(), "team/app", r.second, q, after, n, lim)
		if err != nil {
			t.Fatalf("after %+v: %v", after, err)
		}
		if len(page.Matches) > n {
			t.Fatalf("%d matches, want at most %d", len(page.Matches), n)
		}
		found = append(found, places(page)...)
		if page.Truncated {
			truncated++
		}
		if page.Next == nil {
			return found, pages, truncated
		}
		if *page.Next == after {
			t.Fatalf("no progress after %+v", after)
		}
		after = *page.Next
	}
	t.Fatal("the pages don't end")
	return nil, 0, 0
}

func file(r *testgit.Repo, name, content string) testgit.Entry {
	return testgit.Entry{Mode: "100644", Name: name, ID: r.Blob(content)}
}

func directory(r *testgit.Repo, name string, entries ...testgit.Entry) testgit.Entry {
	return testgit.Entry{Mode: "040000", Name: name, ID: r.Tree(entries...)}
}

// searchTree has names whose order in Git isn't the one of their paths.
func searchTree(r *testgit.Repo) []testgit.Entry {
	return []testgit.Entry{
		file(r, "a.txt", "hit\nmiss\nHit\nhit"),
		directory(r, "a", file(r, "caf\xe9", "hit\n"), directory(r, "deep", file(r, "x", "hit\n"), file(r, "y", "miss\n"))),
		{Mode: "100755", Name: "a0", ID: r.Blob("no\nhit\n")},
		file(r, "bin", "hit\x00\nhit\n"),
		file(r, "empty", ""),
		{Mode: "120000", Name: "link", ID: r.Blob("hit")},
		{Mode: "160000", Name: "module", ID: missingCommit},
		file(r, "z", "hit\n"),
	}
}

func TestRevisionSearch(t *testing.T) {
	r := newRevisionRepo(t, searchTree)
	lim := domain.DefaultRevisionLimits()
	everywhere := []string{"a.txt:1", "a.txt:3", "a.txt:4", "a/caf\xe9:1", "a/deep/x:1", "a0:2", "z:1"}
	for _, c := range []struct {
		q    domain.RevisionSearch
		want []string
	}{
		{domain.RevisionSearch{Query: "HIT"}, everywhere},
		{domain.RevisionSearch{Query: "Hit", CaseSensitive: true}, []string{"a.txt:3"}},
		{domain.RevisionSearch{Query: "hit", PathPrefix: "a/"}, []string{"a/caf\xe9:1", "a/deep/x:1"}},
		{domain.RevisionSearch{Query: "hit", PathPrefix: "a/de"}, []string{"a/deep/x:1"}},
		{domain.RevisionSearch{Query: "hit", PathPrefix: "a/deep/x"}, []string{"a/deep/x:1"}},
		{domain.RevisionSearch{Query: "hit", PathPrefix: "a."}, []string{"a.txt:1", "a.txt:3", "a.txt:4"}},
		{domain.RevisionSearch{Query: "hit", PathPrefix: "a.txt/"}, nil},
		{domain.RevisionSearch{Query: "hit", PathPrefix: "nope"}, nil},
		{domain.RevisionSearch{Query: "h.t"}, nil},
	} {
		for _, n := range []int{1, 2, 3, 500} {
			if got, _, truncated := r.all(t, c.q, n, lim); !slices.Equal(got, c.want) || truncated != 0 {
				t.Errorf("%+v by %d: %q and %d truncated, want %q", c.q, n, got, truncated, c.want)
			}
		}
	}
	// Each limit cuts the search into pages that together have everything.
	for name, limit := range map[string]func(*domain.RevisionLimits){
		"files": func(l *domain.RevisionLimits) { l.SearchFiles = 1 },
		"bytes": func(l *domain.RevisionLimits) { l.Bytes = 40 },
		"time":  func(l *domain.RevisionLimits) { l.SearchTime = -time.Second },
		"entries": func(l *domain.RevisionLimits) {
			l.Entries = 12 // the 8 at the top, and the 4 below
		},
	} {
		small := lim
		limit(&small)
		got, pages, truncated := r.all(t, domain.RevisionSearch{Query: "hit"}, 500, small)
		if !slices.Equal(got, everywhere) {
			t.Errorf("limited %s: %q, want %q", name, got, everywhere)
		}
		if name == "entries" && (pages != 1 || truncated != 0) || name != "entries" && (pages < 2 || truncated != pages-1) {
			t.Errorf("limited %s: %d of %d pages are truncated", name, truncated, pages)
		}
	}
}

func TestRevisionSearchEntryLimit(t *testing.T) {
	r := newRevisionRepo(t, many(10))
	lim := domain.DefaultRevisionLimits()
	lim.Entries = 4
	// What comes after the limit can't be reached, as in a listing.
	got, pages, truncated := r.all(t, domain.RevisionSearch{Query: "no such text"}, 500, lim)
	if len(got) != 0 || pages != 2 || truncated != 2 {
		t.Errorf("%q on %d pages, %d truncated", got, pages, truncated)
	}
	lim.Entries = 10
	if _, pages, truncated := r.all(t, domain.RevisionSearch{Query: "no such text"}, 500, lim); pages != 1 || truncated != 0 {
		t.Errorf("exactly at the limit: %d pages, %d truncated", pages, truncated)
	}
}

func TestRevisionSearchLeavesOutLargeFiles(t *testing.T) {
	const huge = "00000000000000000000000000000000000000b1"
	lim := domain.DefaultRevisionLimits()
	r := newRevisionRepo(t, func(r *testgit.Repo) []testgit.Entry {
		r.CutBlob(huge, 1<<40, "") // reading any of it fails
		return []testgit.Entry{
			file(r, "a", strings.Repeat("x", int(lim.SearchFile)-3)+"hit"),
			file(r, "b", strings.Repeat("x", int(lim.SearchFile)-2)+"hit"),
			{Mode: "100644", Name: "c", ID: huge},
			file(r, "d", "hit"),
		}
	})
	page, err := r.Search(t.Context(), "team/app", r.second, domain.RevisionSearch{Query: "hit"}, domain.RevisionCursor{}, 10, lim)
	if err != nil || !slices.Equal(places(page), []string{"a:1", "d:1"}) || !page.Truncated || page.Next != nil {
		t.Errorf("%q, %+v, %v", places(page), page, err)
	}
	// A file that isn't asked for doesn't count.
	page, err = r.Search(t.Context(), "team/app", r.second, domain.RevisionSearch{Query: "nope", PathPrefix: "d"}, domain.RevisionCursor{}, 10, lim)
	if err != nil || len(page.Matches) != 0 || page.Truncated || page.Next != nil {
		t.Errorf("only d: %+v, %v", page, err)
	}
}

func TestRevisionSearchOddTrees(t *testing.T) {
	lim := domain.DefaultRevisionLimits()
	r := newRevisionRepo(t, func(r *testgit.Repo) []testgit.Entry {
		return []testgit.Entry{
			file(r, "..", "hit"), file(r, "a", "hit\nhit"), file(r, "a", "hit\nhit"), file(r, "b/c", "hit"),
			file(r, strings.Repeat("n", domain.MaxRevisionPath+1), "hit"), file(r, "z", "hit"),
		}
	})
	got, _, truncated := r.all(t, domain.RevisionSearch{Query: "hit"}, 1, lim)
	if truncated == 0 || got[0] != "a:1" || got[len(got)-1] != "z:1" {
		t.Errorf("%q, %d truncated", got, truncated)
	}
}

func TestRevisionSearchRefusals(t *testing.T) {
	r := newRevisionRepo(t, searchTree)
	lim := domain.DefaultRevisionLimits()
	hit := domain.RevisionSearch{Query: "hit"}
	for _, after := range []domain.RevisionCursor{
		{Path: "nope"}, {Path: "a/nope"}, {Path: "z/x"}, {Path: "a", Line: 1}, {Path: "link", Line: 1}, {Path: "link/x"}, {Path: "/a"}, {Line: 1}, {Path: "a", Line: -1},
	} {
		if page, err := r.Search(t.Context(), "team/app", r.second, hit, after, 1, lim); !errors.Is(err, domain.ErrRevisionRequest) {
			t.Errorf("after %+v: %+v, %v", after, page, err)
		}
	}
	if _, err := r.Search(t.Context(), "team/app", r.second, domain.RevisionSearch{}, domain.RevisionCursor{}, 1, lim); !errors.Is(err, domain.ErrRevisionRequest) {
		t.Errorf("no text: %v", err)
	}
	for _, id := range []string{missingCommit, r.tree, "main"} {
		if _, err := r.Search(t.Context(), "team/app", id, hit, domain.RevisionCursor{}, 1, lim); !errors.Is(err, domain.ErrRevisionNotExist) {
			t.Errorf("in %s: %v", id, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Search(ctx, "team/app", r.second, hit, domain.RevisionCursor{}, 1, lim); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}
