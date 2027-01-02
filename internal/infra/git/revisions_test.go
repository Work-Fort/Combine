package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testgit"
)

const missingCommit = "00000000000000000000000000000000000000aa"

type revisionRepo struct {
	*testgit.Repo
	Revisions
	first, second, tree string
}

func newRevisionRepo(t *testing.T, entries func(*testgit.Repo) []testgit.Entry) *revisionRepo {
	t.Helper()
	repos := NewRepositories(t.TempDir())
	r := &revisionRepo{Repo: testgit.New(t, repos.Path("team/app")), Revisions: Revisions{Repos: repos}}
	r.tree = r.Tree(entries(r.Repo)...)
	r.first = r.Commit(r.tree, "one")
	r.second = r.Commit(r.tree, "two", r.first)
	r.SetRefs(map[string]string{"refs/heads/main": r.second})
	return r
}

func readme(r *testgit.Repo) []testgit.Entry {
	return []testgit.Entry{{Mode: "100644", Name: "README.md", ID: r.Blob("hello\n")}}
}

func TestRevisionResolveRef(t *testing.T) {
	r := newRevisionRepo(t, readme)
	tag := r.Tag("v2", "commit", r.first)
	unmerged := r.Commit(r.tree, "unmerged")
	r.SetRefs(map[string]string{
		"refs/heads/main": r.second, "refs/tags/main": r.first, "refs/heads/a/b": r.first,
		"refs/tags/v1": r.first, "refs/tags/v2": tag, "refs/tags/v3": r.Tag("v3", "tag", tag),
		"refs/tags/tree": r.Tag("tree", "tree", r.tree), "refs/heads/refs/heads/odd": r.first,
		"refs/remotes/upstream/heads/private": unmerged, "refs/workfort/imports/i": unmerged,
	})
	for ref, want := range map[string]domain.Revision{
		"":                                    {Ref: "refs/heads/main", Commit: r.second},
		"main":                                {Ref: "refs/heads/main", Commit: r.second},
		"refs/tags/main":                      {Ref: "refs/tags/main", Commit: r.first},
		"a/b":                                 {Ref: "refs/heads/a/b", Commit: r.first},
		"v1":                                  {Ref: "refs/tags/v1", Commit: r.first},
		"v2":                                  {Ref: "refs/tags/v2", Commit: r.first},
		"v3":                                  {Ref: "refs/tags/v3", Commit: r.first},
		"refs/heads/v1":                       {},
		"a":                                   {},
		"tree":                                {},
		"refs/heads/odd":                      {},
		"HEAD":                                {},
		"heads/main":                          {},
		"upstream/heads":                      {},
		r.second[:10]:                         {},
		"x-g" + unmerged:                      {}, // git rev-parse reads this as a commit ID
		"refs/workfort/imports/i":             {},
		"refs/remotes/upstream/heads/private": {},
	} {
		got, err := r.ResolveRef(t.Context(), "team/app", ref)
		if want.Commit == "" {
			if !errors.Is(err, domain.ErrRevisionNotExist) {
				t.Errorf("%q: %+v, %v", ref, got, err)
			}
			continue
		}
		want.Tree = r.tree
		if err != nil || got != want {
			t.Errorf("%q = %+v, %v, want %+v", ref, got, err, want)
		}
	}
	for _, ref := range []string{"main~1", "main^{tree}", "a..b", "-x", "a b", "a*", "a.lock", "@{u}", "a\nb"} {
		if _, err := r.ResolveRef(t.Context(), "team/app", ref); !errors.Is(err, domain.ErrRevisionRequest) {
			t.Errorf("%q: %v", ref, err)
		}
	}
}

func TestRevisionCheckReachable(t *testing.T) {
	r := newRevisionRepo(t, readme)
	unmerged, tagged := r.Commit(r.tree, "unmerged", r.second), r.Commit(r.tree, "tagged")
	r.SetRefs(map[string]string{
		"refs/heads/main": r.second, "refs/tags/t": r.Tag("t", "commit", tagged), "refs/tags/tree": r.tree,
		"refs/remotes/upstream/heads/x": unmerged, "refs/workfort/imports/i": unmerged,
	})
	for name, commit := range map[string]string{"head": r.second, "parent": r.first, "tag": tagged} {
		if err := r.CheckReachable(t.Context(), "team/app", commit); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, id := range map[string]string{
		"unmerged": unmerged, "missing": missingCommit, "tree": r.tree, "blob": r.Blob("hello\n"),
		"short": r.second[:12], "branch": "main", "option": "--all", "upper case": strings.ToUpper(r.second),
	} {
		if err := r.CheckReachable(t.Context(), "team/app", id); !errors.Is(err, domain.ErrRevisionNotExist) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Only a real answer of Git is one: a fault must not look like a missing commit.
	for _, repo := range []string{"team/none", "team"} {
		if err := r.CheckReachable(t.Context(), repo, r.second); err == nil || errors.Is(err, domain.ErrRevisionNotExist) {
			t.Errorf("%s: %v", repo, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.CheckReachable(ctx, "team/app", r.second); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	// The ID of an annotated tag isn't one of a commit.
	if _, err := r.Revision(t.Context(), "team/app", r.Tag("t", "commit", tagged)); !errors.Is(err, domain.ErrRevisionNotExist) {
		t.Errorf("tag: %v", err)
	}
}

func many(n int) func(*testgit.Repo) []testgit.Entry {
	return func(r *testgit.Repo) []testgit.Entry {
		out := make([]testgit.Entry, n)
		id := r.Blob("x")
		for i := range out {
			out[i] = testgit.Entry{Mode: "100644", Name: fmt.Sprintf("f%06d", i), ID: id}
		}
		return out
	}
}

func TestRevisionTreePagesAndCap(t *testing.T) {
	r := newRevisionRepo(t, func(r *testgit.Repo) []testgit.Entry {
		return append(many(9)(r), testgit.Entry{Mode: "040000", Name: "z", ID: r.Tree(many(5)(r)...)})
	})
	for _, c := range []struct {
		dir             string
		skip, n, cap    int
		first           string
		len             int
		more, truncated bool
		err             error
	}{
		{"", 0, 4, 100, "f000000", 4, true, false, nil},
		{"", 8, 4, 100, "f000008", 2, false, false, nil},
		{"", 6, 4, 100, "f000006", 4, false, false, nil},
		{"", 0, 10, 10, "f000000", 10, false, false, nil},
		{"", 0, 10, 9, "f000000", 9, false, true, nil},
		{"", 5, 4, 9, "f000005", 4, false, true, nil},
		{"", 4, 4, 9, "f000004", 4, true, false, nil},
		{"", 9, 4, 8, "", 0, false, false, domain.ErrRevisionLimit},
		{"", 11, 4, 100, "", 0, false, false, domain.ErrRevisionRequest},
		{"z", 0, 9, 15, "f000000", 5, false, false, nil},
		{"z", 0, 9, 13, "f000000", 3, false, true, nil}, // 10 on the way
		{"z", 0, 9, 9, "", 0, false, false, domain.ErrRevisionLimit},
		{"f000000", 0, 9, 9, "", 0, false, false, domain.ErrNotDirectory},
		{"nope", 0, 9, 10, "", 0, false, false, domain.ErrFileNotFound},
	} {
		page, err := r.ReadTree(t.Context(), "team/app", r.second, c.dir, c.skip, c.n, domain.RevisionLimits{Entries: c.cap})
		if !errors.Is(err, c.err) || (err == nil) != (c.err == nil) {
			t.Errorf("%+v: %v", c, err)
			continue
		}
		if err == nil && (len(page.Entries) != c.len || page.Entries[0].Name != c.first || page.More != c.more || page.Truncated != c.truncated || page.Tree != r.tree) {
			t.Errorf("%+v: %+v", c, page)
		}
	}
}

func TestRevisionDefaultEntryCap(t *testing.T) {
	lim := domain.DefaultRevisionLimits()
	r := newRevisionRepo(t, many(lim.Entries+1))
	page, err := r.ReadTree(t.Context(), "team/app", r.second, "", lim.Entries-1, 500, lim)
	if err != nil || len(page.Entries) != 1 || page.More || !page.Truncated {
		t.Errorf("the last page: %+v, %v", page, err)
	}
	if _, err := r.ReadFile(t.Context(), "team/app", r.second, fmt.Sprintf("f%06d", lim.Entries), 0, 1, lim); !errors.Is(err, domain.ErrRevisionLimit) {
		t.Errorf("a file after the cap: %v", err)
	}
}

func TestRevisionLiteralNames(t *testing.T) {
	names := []string{" ", "\"q\"", "..\\up", "a\\b.yml", "c++ 100%", "caf\xe8", "caf\xe9", "new\nline", "\xff"}
	r := newRevisionRepo(t, func(r *testgit.Repo) (out []testgit.Entry) {
		for _, n := range names {
			out = append(out, testgit.Entry{Mode: "100644", Name: n, ID: r.Blob("is " + n)})
		}
		return out
	})
	lim := domain.DefaultRevisionLimits()
	page, err := r.ReadTree(t.Context(), "team/app", r.second, "", 0, 100, lim)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range page.Entries {
		got = append(got, e.Name)
		w, err := r.ReadFile(t.Context(), "team/app", r.second, e.Name, 0, 0, lim)
		if err != nil || string(w.Content) != "is "+e.Name || w.ID != e.ID || w.Size != e.Size {
			t.Errorf("%q: %+v, %v", e.Name, w, err)
		}
	}
	if !slices.Equal(got, names) {
		t.Errorf("names = %q, want %q", got, names)
	}
}

// Git fails if it reads on in these files, so what works was bounded.
func TestRevisionFileReadsNoMoreThanItMust(t *testing.T) {
	const size = 1 << 40
	r := newRevisionRepo(t, func(r *testgit.Repo) []testgit.Entry {
		r.CutBlob("00000000000000000000000000000000000000b0", size, "\x00"+strings.Repeat("x", 4<<20))
		r.CutBlob("00000000000000000000000000000000000000b1", size, "")
		return []testgit.Entry{{Mode: "100644", Name: "cut", ID: "00000000000000000000000000000000000000b0"}, {Mode: "100644", Name: "none", ID: "00000000000000000000000000000000000000b1"}}
	})
	lim := domain.DefaultRevisionLimits()
	for _, offset := range []int64{0, 7999, 8000, 1 << 20, size} {
		w, err := r.ReadFile(t.Context(), "team/app", r.second, "cut", offset, 10, lim)
		if err != nil || w.Size != size || !w.Binary || len(w.Content) != int(min(10, size-offset)) {
			t.Errorf("offset %d: %+v, %v", offset, w, err)
		}
	}
	for offset, want := range map[int64]error{lim.Bytes: domain.ErrRevisionLimit, size - 1: domain.ErrRevisionLimit, size + 1: domain.ErrRevisionRequest, -1: domain.ErrRevisionRequest} {
		if _, err := r.ReadFile(t.Context(), "team/app", r.second, "none", offset, 1, lim); !errors.Is(err, want) {
			t.Errorf("offset %d: %v", offset, err)
		}
	}
	// A file that ends too early is a fault, not a shorter answer.
	if w, err := r.ReadFile(t.Context(), "team/app", r.second, "none", 0, 1, lim); err == nil {
		t.Errorf("a broken file: %+v", w)
	}
}

// Each read starts as few processes as it can, all without the environment of the server.
func TestRevisionSubprocessesPerRead(t *testing.T) {
	r := newRevisionRepo(t, func(r *testgit.Repo) []testgit.Entry {
		return []testgit.Entry{{Mode: "040000", Name: "a", ID: r.Tree(testgit.Entry{Mode: "040000", Name: "b", ID: r.Tree(many(300)(r)...)})}}
	})
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := fmt.Sprintf("#!/bin/sh\necho start >>'%[1]s'\nenv >>'%[1]s.env'\nexec '%[2]s' \"$@\"\n", log, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil { //nolint:gosec // it is a program
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("COMBINE_TEST_SECRET", "s3cret")
	t.Setenv("GIT_DIR", "/nonexistent")
	ctx, lim := t.Context(), domain.DefaultRevisionLimits()
	for _, c := range []struct {
		name string
		want int
		do   func() error
	}{
		{"check", 1, func() error { return r.CheckReachable(ctx, "team/app", r.first) }},
		{"commit", 1, func() error { _, err := r.Revision(ctx, "team/app", r.first); return err }},
		{"branch", 1, func() error { _, err := r.ResolveRef(ctx, "team/app", "main"); return err }},
		{"default branch", 2, func() error { _, err := r.ResolveRef(ctx, "team/app", ""); return err }},
		{"300 entries", 1, func() error { _, err := r.ReadTree(ctx, "team/app", r.first, "a/b", 0, 300, lim); return err }},
		{"file", 1, func() error { _, err := r.ReadFile(ctx, "team/app", r.first, "a/b/f000299", 0, 0, lim); return err }},
		{"search of 300 files", 1, func() error {
			_, err := r.Search(ctx, "team/app", r.first, domain.RevisionSearch{Query: "x"}, domain.RevisionCursor{}, 500, lim)
			return err
		}},
	} {
		_ = os.Remove(log)
		if err := c.do(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		out, _ := os.ReadFile(log)
		if got := strings.Count(string(out), "start"); got != c.want {
			t.Errorf("%s started %d processes, want %d", c.name, got, c.want)
		}
	}
	env, err := os.ReadFile(log + ".env")
	if err != nil || !strings.Contains(string(env), "GIT_NO_LAZY_FETCH=1") || strings.Contains(string(env), "s3cret") || strings.Contains(string(env), "GIT_DIR") {
		t.Errorf("environment: %v\n%s", err, env)
	}
}
