package objectgit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	disk "github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/tests/testgit"
)

// revisionTwin is a repository with two commits that have the same tree.
type revisionTwin struct {
	*testgit.Repo
	*twin
	reader              Revisions
	first, second, tree string
}

// newRevisionTwin makes the entries of the tree. setRefs may return more refs than main.
func newRevisionTwin(t *testing.T, entries func(*testgit.Repo) []testgit.Entry, setRefs func(*revisionTwin) map[string]string, change func(*Limits)) *revisionTwin {
	t.Helper()
	dir := t.TempDir()
	r := &revisionTwin{Repo: testgit.New(t, disk.NewRepositories(dir).Path("team/app"))}
	r.tree = r.Tree(entries(r.Repo)...)
	r.first = r.Commit(r.tree, "one")
	r.second = r.Commit(r.tree, "two", r.first)
	refs := map[string]string{"refs/heads/main": r.second}
	if setRefs != nil {
		for name, id := range setRefs(r) {
			refs[name] = id
		}
	}
	r.SetRefs(refs)
	r.twin = newTwin(t, memoryStore(t), dir, change)
	r.reader = Revisions{Repos: r.repos}
	return r
}

// both compares a method of the two readers.
func (r *revisionTwin) both(t *testing.T, what string, call func(domain.RevisionReader) (any, error)) (any, error) {
	t.Helper()
	return same(t, what, func() (any, error) { return call(r.onDisk) }, func() (any, error) { return call(r.reader) })
}

func fileEntry(r *testgit.Repo, mode, name, content string) testgit.Entry {
	return testgit.Entry{Mode: mode, Name: name, ID: r.Blob(content)}
}

// oddTree has names, modes and an order that are special in some way.
func oddTree(r *testgit.Repo) []testgit.Entry {
	dir := r.Tree(fileEntry(r, "100644", "caf\xe9", "hit\n"), testgit.Entry{Mode: "040000", Name: "deep", ID: r.Tree(fileEntry(r, "100644", "x", "hit\n"))})
	return []testgit.Entry{
		fileEntry(r, "100644", " ", "space"), fileEntry(r, "100664", "\"q\"", "hit\nmiss\nHit\nhit"),
		fileEntry(r, "100644", "a.txt", "hit\nmiss\nHit\nhit"),
		{Mode: "040000", Name: "a", ID: dir},
		fileEntry(r, "100755", "a0", "no\nhit\n"),
		fileEntry(r, "100644", "bin", "hit\x00\nhit\n"), fileEntry(r, "100644", "empty", ""), fileEntry(r, "120000", "link", "hit"),
		{Mode: "160000", Name: "module", ID: missingID},
		fileEntry(r, "100644", "new\nline", "hit"), fileEntry(r, "100644", "z", "hit\n"),
	}
}

func TestRevisionsLikeOnDisk(t *testing.T) {
	ctx := t.Context()
	var ids []string
	r := newRevisionTwin(t, oddTree, func(r *revisionTwin) map[string]string {
		tag := r.Tag("v2", "commit", r.first)
		unmerged, tagged := r.Commit(r.tree, "unmerged", r.second), r.Commit(r.tree, "tagged")
		ids = []string{r.first, r.second, tag, unmerged, tagged, r.tree, r.Blob("hit\n"), missingID, domain.ZeroOID, r.second[:12], "main", "--all", strings.ToUpper(r.second), ""}
		return map[string]string{
			"refs/tags/main": r.first, "refs/heads/a/b": r.first, "refs/tags/v1": r.first, "refs/tags/v2": tag,
			"refs/tags/v3": r.Tag("v3", "tag", tag), "refs/tags/tree": r.Tag("tree", "tree", r.tree), "refs/tags/rawtree": r.tree,
			"refs/tags/t": r.Tag("t", "commit", tagged), "refs/heads/refs/heads/odd": r.first, "refs/remotes/upstream/heads/private": unmerged,
		}
	}, nil)
	for _, ref := range []string{
		"", "main", "refs/tags/main", "a/b", "v1", "v2", "v3", "tree", "rawtree", "t", "refs/heads/v1", "a", "refs/heads/odd", "HEAD", "private",
		"refs/remotes/upstream/heads/private", "main~1", "-x", "a..b", r.second,
	} {
		_, _ = r.both(t, "ref "+ref, func(g domain.RevisionReader) (any, error) { return g.ResolveRef(ctx, "team/app", ref) })
	}
	for _, id := range ids {
		_, _ = r.both(t, "revision "+id, func(g domain.RevisionReader) (any, error) { return g.Revision(ctx, "team/app", id) })
		_, _ = r.both(t, "reachable "+id, func(g domain.RevisionReader) (any, error) { return nil, g.CheckReachable(ctx, "team/app", id) })
	}
	random := rand.New(rand.NewPCG(1, 15))
	paths := []string{"", "a", "a/deep", "a/deep/x", "a/caf\xe9", " ", "\"q\"", "a.txt", "a0", "bin", "empty", "link", "module", "new\nline", "none", "a/none", "a.txt/x", "../a", "/a", "a/"}
	for _, path := range paths {
		for range 4 {
			lim := domain.DefaultRevisionLimits()
			if random.IntN(2) == 0 {
				lim.Entries, lim.Bytes = 1+random.IntN(15), int64(1+random.IntN(20))
			}
			commit, skip, n := ids[random.IntN(2)], random.IntN(13), 1+random.IntN(6)
			what := fmt.Sprintf("%q %d %d %+v", path, skip, n, lim)
			_, _ = r.both(t, "tree "+what, func(g domain.RevisionReader) (any, error) {
				p, err := g.ReadTree(ctx, "team/app", commit, path, skip, n, lim)
				return p, err
			})
			_, _ = r.both(t, "file "+what, func(g domain.RevisionReader) (any, error) {
				p, err := g.ReadFile(ctx, "team/app", commit, path, int64(skip), n, lim)
				return p, err
			})
			lim.Download = int64(random.IntN(20))
			_, _ = r.both(t, "stream "+what, func(g domain.RevisionReader) (any, error) {
				var out string
				err := g.StreamFile(ctx, "team/app", commit, path, lim, func(f domain.RevisionFile) error {
					b, err := io.ReadAll(f.Content)
					out = fmt.Sprint(f.ID, f.Size, string(b))
					return err
				})
				return out, err
			})
		}
	}
	for _, q := range []domain.RevisionSearch{
		{Query: "HIT"},
		{Query: "Hit", CaseSensitive: true},
		{Query: "hit", PathPrefix: "a/"},
		{Query: "hit", PathPrefix: "a/de"},
		{Query: "hit", PathPrefix: "a."},
		{Query: "hit", PathPrefix: "nope"},
		{Query: "h.t"},
		{Query: ""},
	} {
		for i := range 6 {
			lim := domain.DefaultRevisionLimits()
			if i%2 == 0 {
				lim.Entries, lim.Bytes, lim.SearchFiles, lim.SearchFile = 11+random.IntN(8), int64(20+random.IntN(40)), 1+random.IntN(6), int64(5+random.IntN(20))
			}
			var after domain.RevisionCursor
			n := 1 + random.IntN(4)
			for range 20 {
				page, err := r.both(t, fmt.Sprintf("search %+v %+v %d %+v", q, after, n, lim), func(g domain.RevisionReader) (any, error) {
					p, err := g.Search(ctx, "team/app", r.second, q, after, n, lim)
					return p, err
				})
				if err != nil || page.(*domain.RevisionSearchPage).Next == nil {
					break
				}
				after = *page.(*domain.RevisionSearchPage).Next
			}
		}
	}

	// A fault must not look like a missing commit.
	if err := r.reader.CheckReachable(ctx, "team/none", r.second); !errors.Is(err, domain.ErrRepoNotFound) || errors.Is(err, domain.ErrRevisionNotExist) {
		t.Errorf("no repository: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.reader.CheckReachable(canceled, "team/app", r.second); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

// The limits of the contract hold with their real numbers.
func TestRevisionDefaultLimits(t *testing.T) {
	lim := domain.DefaultRevisionLimits()
	big := strings.Repeat("0123456789abcdef", int(lim.Bytes+1<<20)/16)
	r := newRevisionTwin(t, func(r *testgit.Repo) []testgit.Entry {
		out := []testgit.Entry{fileEntry(r, "100644", "big", big)}
		id := r.Blob("x")
		for i := range lim.Entries {
			out = append(out, testgit.Entry{Mode: "100644", Name: fmt.Sprintf("f%06d", i), ID: id})
		}
		return out
	}, nil, func(l *Limits) { l.BlockBytes = 64 << 10 })
	ctx := t.Context()
	for _, c := range []struct {
		skip, n int
	}{{0, domain.RevisionPageSize(0)}, {0, domain.RevisionPageSize(1000)}, {lim.Entries - 1, 500}, {lim.Entries, 500}} {
		_, _ = r.both(t, fmt.Sprintf("tree %+v", c), func(g domain.RevisionReader) (any, error) {
			return g.ReadTree(ctx, "team/app", r.second, "", c.skip, c.n, lim)
		})
	}
	for _, offset := range []int64{0, 1 << 20, lim.Bytes - 10, lim.Bytes, int64(len(big)), int64(len(big)) + 1, -1} {
		for _, n := range []int{0, 10, 1 << 20} {
			_, _ = r.both(t, fmt.Sprintf("file %d %d", offset, n), func(g domain.RevisionReader) (any, error) {
				return g.ReadFile(ctx, "team/app", r.second, "big", offset, n, lim)
			})
		}
	}
	_, _ = r.both(t, "last file", func(g domain.RevisionReader) (any, error) {
		return g.ReadFile(ctx, "team/app", r.second, fmt.Sprintf("f%06d", lim.Entries-1), 0, 0, lim)
	})
}

// A large file that is stored as a whole never is in memory as a whole.
func TestLargeFilesAreStreamed(t *testing.T) {
	random := make([]byte, 24<<20)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(random)
	r := newRevisionTwin(t, func(r *testgit.Repo) []testgit.Entry {
		return []testgit.Entry{fileEntry(r, "100644", "large", string(random))}
	}, nil, func(l *Limits) { l.BlockBytes, l.CacheBytes, l.MaxMemoryBytes = 256<<10, 1<<20, 10<<20 })
	err := r.reader.StreamFile(t.Context(), "team/app", r.second, "large", domain.DefaultRevisionLimits(), func(f domain.RevisionFile) error {
		b, err := io.ReadAll(f.Content)
		if string(b) != string(random) {
			t.Error("another content")
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
	if _, err := r.reader.ReadFile(t.Context(), "team/app", r.second, "large", 15<<20, 100, domain.DefaultRevisionLimits()); err != nil {
		t.Error(err)
	}
}

// What a call sees is what was there when it began, also if the branch is changed and the
// repository gets new packs meanwhile.
func TestReadsArePinned(t *testing.T) {
	h := newHistory(t, 60, 30)
	w := newTwin(t, memoryStore(t), h.dir, nil)
	ctx := t.Context()
	g := Revisions{Repos: w.repos}
	rev, err := g.ResolveRef(ctx, "team/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	before, err := g.ReadTree(ctx, "team/app", rev.Commit, "", 0, 100, domain.DefaultRevisionLimits())
	if err != nil {
		t.Fatal(err)
	}
	o, err := w.repo.objects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer o.close()
	merged := 0
	for i := range 29 {
		if _, err := w.objects.MergeBranches(ctx, "main", fmt.Sprintf("b%d", i), "", "m"); err == nil {
			merged++
		}
	}
	if merged == 0 {
		t.Fatal("nothing was merged")
	}
	after, err := g.ReadTree(ctx, "team/app", rev.Commit, "", 0, 100, domain.DefaultRevisionLimits())
	if err != nil || show(after) != show(before) {
		t.Errorf("the commit has another tree now: %v", err)
	}
	tip, err := w.objects.RefID("refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.node(mustOID(t, tip)); !missing(err) {
		t.Errorf("a call that began before the merges sees them: %v", err)
	}
}
