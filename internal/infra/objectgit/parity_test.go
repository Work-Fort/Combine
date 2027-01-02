package objectgit

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Combine/internal/domain"
	disk "github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/objectstore"
	"github.com/Work-Fort/Combine/internal/infra/postgres"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// eachStore runs fn on SQLite in memory and, if COMBINE_TEST_POSTGRES_DSN names a
// disposable database, on PostgreSQL.
func eachStore(t *testing.T, fn func(t *testing.T, st domain.Store)) {
	t.Run("sqlite", func(t *testing.T) { fn(t, memoryStore(t)) })
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		st, err := postgres.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		if _, err := db.ExecContext(t.Context(), `DELETE FROM repos; DELETE FROM git_pending_pushes; DELETE FROM object_deletions`); err != nil {
			t.Fatal(err)
		}
		fn(t, st)
	})
}

func memoryStore(t *testing.T) domain.Store {
	t.Helper()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// stateless runs fn in a process that finds no programs and can't make temporary files.
func stateless(t *testing.T, fn func()) {
	t.Helper()
	for name, value := range map[string]string{"TMPDIR": "/nonexistent", "PATH": "/nonexistent", "HOME": "/nonexistent"} {
		before := os.Getenv(name)
		if err := os.Setenv(name, value); err != nil {
			t.Fatal(err)
		}
		defer os.Setenv(name, before) //nolint:errcheck // it worked before
	}
	fn()
}

// twin is the same repository on disk and in object storage.
type twin struct {
	disk   *disk.Repository
	onDisk domain.RevisionReader

	bucket  *objectstore.Memory
	store   domain.Store
	repos   *Repositories
	objects domain.GitRepository
	repo    *Repository
}

// newTwin copies the bare repository team/app in dir.
func newTwin(t *testing.T, st domain.Store, dir string, change func(*Limits)) *twin {
	t.Helper()
	repos := disk.NewRepositories(dir)
	path := repos.Path("team/app")
	onDisk, err := disk.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	w := &twin{disk: onDisk, onDisk: disk.Revisions{Repos: repos}, bucket: objectstore.NewMemory(), store: st}
	engine := testEngine(t, w.bucket, change)
	w.repos = NewRepositories(engine, st)
	w.repo = w.create(t, "team/app")
	w.objects = w.repo

	var updates []domain.GitRefUpdate
	var tips []OID
	refs := git(t, path, "", "for-each-ref", "--format=%(objectname) %(refname)")
	for line := range strings.Lines(refs) {
		id, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		updates = append(updates, domain.GitRefUpdate{Name: name, Old: domain.ZeroOID, New: id})
		tips = append(tips, mustOID(t, id))
	}
	pack := []byte(git(t, path, "", "pack-objects", "--all", "--stdout", "-q"))
	w.receive(t, pack, tips...)
	if err := st.CompareAndSwapRefs(t.Context(), domain.GitRefChange{RepoID: w.repo.id, Generation: w.repo.generation, Updates: updates}); err != nil {
		t.Fatal(err)
	}
	return w
}

// receive adds a pack to the repository.
func (w *twin) receive(t *testing.T, pack []byte, tips ...OID) {
	t.Helper()
	s, err := w.repos.engine.Receive(t.Context(), bytes.NewReader(pack), ReceiveOptions{
		RepoID: w.repo.id, Generation: w.repo.generation, PushID: "setup", ReservationID: "setup", Tips: tips,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.Promote(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.store.PublishGitPack(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}

// create makes an empty repository with a record.
func (w *twin) create(t *testing.T, name string) *Repository {
	t.Helper()
	if err := w.store.CreateRepo(t.Context(), &domain.Repo{Name: name}); err != nil {
		t.Fatal(err)
	}
	r, err := w.repos.Create(t.Context(), name, "")
	if err != nil {
		t.Fatal(err)
	}
	return r.(*Repository)
}

// same compares what both adapters return. Errors have to be of the same kind, but not to
// say the same.
func same[T any](t *testing.T, what string, onDisk, inObjects func() (T, error)) (T, error) {
	t.Helper()
	want, wantErr := onDisk()
	var got T
	var err error
	stateless(t, func() { got, err = inObjects() })
	if (err == nil) != (wantErr == nil) {
		t.Errorf("%s: error %v; on disk %v", what, err, wantErr)
		return got, err
	}
	for _, kind := range []error{
		domain.ErrRevisionNotExist, domain.ErrReferenceNotExist, domain.ErrFileNotFound, domain.ErrNotBlob, domain.ErrRefConflict,
		domain.ErrRevisionLimit, domain.ErrRevisionRequest, domain.ErrNotDirectory, domain.ErrRepoNotFound,
	} {
		if errors.Is(err, kind) != errors.Is(wantErr, kind) {
			t.Errorf("%s: error %v; on disk %v", what, err, wantErr)
		}
	}
	if err == nil && !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n%s\non disk:\n%s", what, show(got), show(want))
	}
	return got, err
}

func show(v any) string {
	s := fmt.Sprintf("%+v", v)
	if r := reflect.ValueOf(v); r.Kind() == reflect.Pointer && !r.IsNil() {
		s = fmt.Sprintf("%+v", r.Elem())
	}
	return s[:min(len(s), 6000)]
}

// both is same for a method of the repository.
func both[T any](t *testing.T, w *twin, what string, call func(domain.GitRepository) (T, error)) (T, error) {
	t.Helper()
	return same(t, what, func() (T, error) { return call(w.disk) }, func() (T, error) { return call(w.objects) })
}

type history struct {
	dir     string
	commits []string
	trees   []map[string]string // what the files of each commit are
}

// newHistory makes random commits in the repository team/app below a directory: branches,
// merges, renames, changes of types and modes, and times that go back. Branch b<n> is at
// commit n.
func newHistory(t *testing.T, seed uint64, n int) *history { return makeHistory(t, seed, n, false) }

// makeHistory leaves out what the patches from disk show wrongly if plain is set: names that
// aren't ASCII, and new modes of unchanged files.
func makeHistory(t *testing.T, seed uint64, n int, plain bool) *history {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 9))
	h := &history{dir: t.TempDir()}
	path := disk.NewRepositories(h.dir).Path("team/app")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, path, "", "init", "-q", "--bare", "-b", "main")

	pick := func(files map[string]string) string {
		names := sortedKeys(files)
		if len(names) == 0 {
			return ""
		}
		return names[r.IntN(len(names))]
	}
	newName := func() string {
		name := []string{"a", "b", "readme.md", "x y", "ü", "main.go"}[r.IntN(6)]
		if plain && name == "ü" {
			name = "u"
		}
		for range r.IntN(3) {
			name = []string{"src", "docs", "lib"}[r.IntN(3)] + "/" + name
		}
		return name
	}
	text := func() string {
		var b strings.Builder
		for i := range 5 + r.IntN(40) {
			fmt.Fprintf(&b, "%d line %x\n", i, r.IntN(1000))
		}
		return b.String()
	}
	var in strings.Builder
	when := int64(1700000000)
	data := func(s string) { fmt.Fprintf(&in, "data %d\n%s\n", len(s), s) }
	for i := range n {
		files := map[string]string{} // the mode, a space, and the content
		var parents []int
		if i > 0 {
			parents = append(parents, max(0, i-1-r.IntN(4)))
			for name, c := range h.trees[parents[0]] {
				files[name] = c
			}
			if r.IntN(4) == 0 {
				if other := max(0, i-1-r.IntN(6)); other != parents[0] {
					parents = append(parents, other)
					for _, name := range sortedKeys(h.trees[other]) {
						if r.IntN(2) == 0 {
							files[name] = h.trees[other][name]
						}
					}
				}
			}
		} else {
			for range 8 {
				files[newName()] = "100644 " + text()
			}
		}
		for range r.IntN(4) {
			name := pick(files)
			if name == "" {
				break
			}
			mode, old, _ := strings.Cut(files[name], " ")
			switch r.IntN(12) {
			case 0:
				delete(files, name)
			case 1, 2:
				delete(files, name)
				files[newName()] = mode + " " + old
			case 3:
				files[newName()] = "100644 " + text()
			case 4:
				if plain {
					break
				}
				files[name] = map[string]string{"100644": "100755", "100755": "100644", "120000": "120000"}[mode] + " " + old
			case 5:
				files[newName()] = "120000 " + "target" + fmt.Sprint(r.IntN(3))
			case 6:
				files[newName()] = "100644 bin\x00" + text()
			default:
				if mode == "120000" {
					break
				}
				lines := strings.SplitAfter(old, "\n")
				for range 1 + r.IntN(3) {
					at := r.IntN(len(lines))
					switch r.IntN(3) {
					case 0:
						lines[at] = fmt.Sprintf("changed %x\n", r.IntN(1000))
					case 1:
						lines = slices.Insert(lines, at, fmt.Sprintf("new %x\n", r.IntN(1000)))
					case 2:
						lines = slices.Delete(lines, at, min(len(lines), at+1+r.IntN(3)))
						if len(lines) == 0 {
							lines = []string{""}
						}
					}
				}
				files[name] = mode + " " + strings.Join(lines, "")
			}
		}
		// A file can't be where a directory is.
		for _, name := range sortedKeys(files) {
			for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
				delete(files, dir)
			}
		}
		h.trees = append(h.trees, files)

		when += int64(r.IntN(5)-1) * 100
		fmt.Fprintf(&in, "commit refs/heads/b%d\nmark :%d\nauthor Änn <ann@example.com> %d +0230\ncommitter Bob <bob@example.com> %d -0700\n", i, i+1, when-50, when)
		data(fmt.Sprintf("commit %d\n\nbody\n", i))
		for j, p := range parents {
			fmt.Fprintf(&in, "%s :%d\n", []string{"from", "merge"}[j], p+1)
		}
		in.WriteString("deleteall\n")
		for _, name := range sortedKeys(files) {
			mode, c, _ := strings.Cut(files[name], " ")
			fmt.Fprintf(&in, "M %s inline \"%s\"\n", mode, name)
			data(c)
		}
	}
	fmt.Fprintf(&in, "reset refs/heads/main\nfrom :%d\n\n", n)
	fmt.Fprintf(&in, "tag v1\nfrom :%d\ntagger A <a@example.com> 1700000000 +0000\n", n/2+1)
	data("a tag\n")
	git(t, path, in.String(), "fast-import", "--quiet", "--force")
	for i := range n {
		h.commits = append(h.commits, strings.TrimSpace(git(t, path, "", "rev-parse", fmt.Sprintf("refs/heads/b%d", i))))
	}
	return h
}

func sortedKeys(m map[string]string) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func TestHistoryLikeGit(t *testing.T) {
	for seed := range uint64(2) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			ctx := t.Context()
			h := newHistory(t, seed, 40)
			w := newTwin(t, memoryStore(t), h.dir, nil)
			r := rand.New(rand.NewPCG(seed, 10))

			both(t, w, "latest time", func(g domain.GitRepository) (int64, error) {
				at, err := g.LatestCommitTime() // in any zone
				return at.Unix(), err
			})
			for _, prefix := range []string{"refs/heads/", "refs/tags/", "refs/", "refs/none/"} {
				both(t, w, "ref IDs "+prefix, func(g domain.GitRepository) (map[string]string, error) { return g.RefIDs(ctx, prefix) })
				both(t, w, "refs "+prefix, func(g domain.GitRepository) ([]domain.RefInfo, error) { return g.ListRefs(ctx, prefix) })
			}
			both(t, w, "tips", func(g domain.GitRepository) (map[string]string, error) {
				return g.BranchTips(ctx, []string{"main", "b3", "nothing", "v1"})
			})
			for _, rev := range []string{
				"HEAD", "main", "v1", "v1^{commit}", "b7~2", "b9^", "b20^2", "refs/heads/b3", "heads/b3", "tags/v1", "b1~40", "nothing", "",
				"-x", "main^{tree}", "main^{}", h.commits[5], h.commits[5][:10], strings.ToUpper(h.commits[5]), "b0^", "b5^0", "a..b", domain.ZeroOID, missingID,
			} {
				both(t, w, "resolve "+rev, func(g domain.GitRepository) (string, error) { return g.ResolveCommit(ctx, rev) })
				both(t, w, "has "+rev, func(g domain.GitRepository) (bool, error) { return g.HasCommit(ctx, rev), nil })
			}
			paths := []string{"", "src", "docs/a", "readme.md", "a", "src/", "none", "lib/src"}
			for range 30 {
				a, b := fmt.Sprintf("b%d", r.IntN(40)), fmt.Sprintf("b%d", r.IntN(40))
				revs := [][]string{{"HEAD"}, {a}, {a, "^" + b}, {a, b}, {"^" + b, a, "v1"}}[r.IntN(5)]
				path, skip, limit := paths[r.IntN(len(paths))], r.IntN(4), r.IntN(50)
				both(t, w, fmt.Sprintf("log %v %q %d %d", revs, path, skip, limit), func(g domain.GitRepository) ([]domain.CommitInfo, error) {
					return g.CommitLog(ctx, revs, path, skip, limit)
				})
				both(t, w, fmt.Sprintf("count %v", revs), func(g domain.GitRepository) (int, error) { return g.CountRevs(ctx, revs) })
				both(t, w, "ancestor "+a+" "+b, func(g domain.GitRepository) (bool, error) { return g.IsAncestor(ctx, a, b) })
				both(t, w, "merge base "+a+" "+b, func(g domain.GitRepository) (string, error) { return g.MergeBaseOf(ctx, a, b) })
				both(t, w, "commits between "+a+" "+b, func(g domain.GitRepository) ([]domain.CommitInfo, error) { return g.CommitsBetween(a, b) })
			}
			for range 20 {
				rev := fmt.Sprintf("b%d", r.IntN(40))
				query, limit := []string{"", "READ", "src/", "ü", "zz"}[r.IntN(5)], 1+r.IntN(10)
				type found struct {
					Paths []string
					More  bool
				}
				both(t, w, fmt.Sprintf("find %s %q", rev, query), func(g domain.GitRepository) (found, error) {
					p, more, err := g.FindPaths(ctx, rev, query, limit)
					return found{append([]string{}, p...), more}, err
				})
				for _, p := range append(sortedKeys(h.trees[r.IntN(40)])[:1], "src", "none/a", "", "../a") {
					both(t, w, "lines "+rev+" "+p, func(g domain.GitRepository) (*domain.BlobLines, error) { return g.BlobLines(ctx, rev, p, 2, 12) })
				}
			}
		})
	}
}

const missingID = "00000000000000000000000000000000000000aa"

func TestDiffsLikeGit(t *testing.T) {
	h := newHistory(t, 21, 60)
	w := newTwin(t, memoryStore(t), h.dir, nil)
	r := rand.New(rand.NewPCG(1, 11))
	var lim domain.DiffLimits
	for i := range 80 {
		a, b := fmt.Sprintf("b%d", r.IntN(60)), fmt.Sprintf("b%d", r.IntN(60))
		if i%4 == 0 {
			b = a + "^"
		}
		lim = domain.DiffLimits{MaxFiles: 100, MaxFileLines: 500, MaxFileBytes: 50 << 10, MaxTotalLines: 3000, MaxTotalBytes: 200 << 10}
		if i%10 == 9 {
			lim.MaxFiles = 2
		}
		both(t, w, "diff "+a+" "+b, func(g domain.GitRepository) (*domain.StructuredDiff, error) {
			return g.StructuredDiff(t.Context(), a, b, lim)
		})
	}
	empty, err := both(t, w, "empty tree", func(g domain.GitRepository) (string, error) { return g.EmptyTree(t.Context()) })
	if err != nil {
		t.Fatal(err)
	}
	both(t, w, "first diff", func(g domain.GitRepository) (*domain.StructuredDiff, error) {
		return g.StructuredDiff(t.Context(), empty, "b0", lim)
	})
}

func TestPatchesLikeOnDisk(t *testing.T) {
	h := makeHistory(t, 22, 60, true)
	w := newTwin(t, memoryStore(t), h.dir, nil)
	r := rand.New(rand.NewPCG(1, 14))
	for range 60 {
		a, b := fmt.Sprintf("b%d", r.IntN(60)), fmt.Sprintf("b%d", r.IntN(60))
		both(t, w, "patch "+a+" "+b, func(g domain.GitRepository) (string, error) { return g.PatchBetween(a, b) })
	}
}

// mergeSeeds can be raised to look for differences to Git.
var mergeSeeds = flag.Int("merge-seeds", 5, "how many random histories to merge in")

// Merges give the same tree as in Git, or conflict where it does. In a few odd cases, such as
// two links that got the same name while one of their old names became a file, Git drops
// one and sees no conflict. Here it is one.
func TestMergeTreesLikeGit(t *testing.T) {
	t.Parallel()
	for seed := range uint64(*mergeSeeds) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			h := newHistory(t, 30+seed, 50)
			w := newTwin(t, memoryStore(t), h.dir, nil)
			path := disk.NewRepositories(h.dir).Path("team/app")
			r := rand.New(rand.NewPCG(seed, 12))
			clean, conflicts, stricter := 0, 0, 0
			for range 80 {
				i, j := r.IntN(50), r.IntN(50)
				want, conflict := gitMergeTree(t, path, h.commits[i], h.commits[j])
				o, err := w.repo.objects(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				got, err := o.mergeCommits(mustOID(t, h.commits[i]), mustOID(t, h.commits[j]))
				o.close()
				switch {
				case err != nil && !errors.Is(err, domain.ErrMergeConflict):
					t.Errorf("merge b%d b%d: %v", i, j, err)
				case err != nil && !conflict:
					stricter++
					t.Logf("merge b%d b%d: %v; not for Git", i, j, err)
				case err == nil && conflict:
					t.Errorf("merge b%d b%d: %v; Git says conflict: %v\n%s", i, j, err, conflict, want)
				case conflict:
					conflicts++
				case got.String() != want:
					t.Errorf("merge b%d b%d: tree %s, not %s\n%s", i, j, got, want, git(t, path, "", "merge-base", "--all", h.commits[i], h.commits[j]))
				default:
					clean++
				}
			}
			if clean < 20 || conflicts < 5 || stricter > 2 {
				t.Errorf("%d clean, %d conflicts, %d only here", clean, conflicts, stricter)
			}
		})
	}
}

// branches copies refs of a history so that merges can move them.
func setBranches(t *testing.T, w *twin, to map[string]string) {
	t.Helper()
	for name, id := range to {
		ref := "refs/heads/" + name
		for _, g := range []domain.GitRepository{w.disk, w.objects} {
			old, err := g.RefID(ref)
			if errors.Is(err, domain.ErrReferenceNotExist) {
				old, err = domain.ZeroOID, nil
			}
			if err == nil {
				err = g.UpdateRefCAS(context.WithoutCancel(t.Context()), ref, id, old)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// described is a commit without its committer's time, which the adapters can't share.
func described(g domain.GitRepository, res *domain.MergeResult, err error) (string, error) {
	if err != nil {
		return "", err
	}
	log, err := g.CommitLog(context.Background(), []string{"target"}, "", 0, 60)
	if err != nil {
		return "", err
	}
	if log[0].SHA != res.MergeCommit {
		return "", fmt.Errorf("the branch is at %s, not %s", log[0].SHA, res.MergeCommit)
	}
	var b strings.Builder
	fmt.Fprintln(&b, res.TreeHash)
	for _, c := range log {
		date := c.Date.String()
		if c.Author == "Combine" {
			date = "now"
		}
		fmt.Fprintf(&b, "%q %s <%s> %s %d\n", c.Message, c.Author, c.AuthorEmail, date, len(c.Parents))
	}
	return b.String(), nil
}

// Branches merged in all three ways are the same afterwards, and what was published is a
// whole repository for Git.
func TestMergeBranchesLikeGit(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		h := newHistory(t, 50, 40)
		w := newTwin(t, st, h.dir, nil)
		r := rand.New(rand.NewPCG(5, 13))
		merged := map[string]int{}
		for i := range 45 {
			a, b := r.IntN(40), r.IntN(40)
			setBranches(t, w, map[string]string{"target": h.commits[a], "topic": h.commits[b]})
			how := []string{"merge", "squash", "rebase"}[i%3]
			_, err := both(t, w, fmt.Sprintf("%s b%d into b%d", how, b, a), func(g domain.GitRepository) (string, error) {
				var res *domain.MergeResult
				var err error
				switch how {
				case "merge":
					res, err = g.MergeBranches(ctx, "target", "topic", h.commits[b], "Merge topic\n\nbody")
				case "squash":
					res, err = g.SquashBranches(ctx, "target", "topic", strings.ToUpper(h.commits[b]), "Squash topic\n")
				case "rebase":
					res, err = g.RebaseBranches(ctx, "target", "topic", "")
				}
				return described(g, res, err)
			})
			if err == nil {
				merged[how]++
			}
			if err != nil {
				if id, _ := w.objects.RefID("refs/heads/target"); id != h.commits[a] {
					t.Errorf("target is at %s after %v", id, err)
				}
			}
			ok, mergeErr := both(t, w, "mergeable", func(g domain.GitRepository) (bool, error) { return g.IsMergeable(ctx, h.commits[a], h.commits[b]) })
			if how != "rebase" && mergeErr == nil && ok != (err == nil) {
				t.Errorf("mergeable is %v, but the merge gave %v", ok, err)
			}
		}
		if merged["merge"] < 4 || merged["squash"] < 4 || merged["rebase"] < 3 {
			t.Errorf("only %v worked", merged)
		}
		w.checkClean(t)
		w.fsck(t)
	})
}

// checkClean checks that nothing is left of the merges but live packs.
func (w *twin) checkClean(t *testing.T) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	pushes, err := w.store.ListGitPendingPushes(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || len(pushes) != 0 {
		t.Errorf("pushes are left: %+v, %v", pushes, err)
	}
	known := map[string]bool{}
	for _, p := range w.packs(t) {
		known[p.PackKey], known[p.IdxKey] = true, true
	}
	queued, err := w.store.ListObjectDeletions(ctx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range queued {
		if known[d.StorageKey] {
			t.Errorf("%s is live and queued for deletion", d.StorageKey)
		}
		known[d.StorageKey] = true
	}
	err = w.bucket.ListPrefix(ctx, "fort/", func(o domain.ObjectInfo) error {
		if !known[o.Key] {
			t.Errorf("nobody knows of %s", o.Key)
		}
		delete(known, o.Key)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (w *twin) packs(t *testing.T) []domain.GitPack {
	t.Helper()
	packs, err := w.store.ListGitPacks(context.WithoutCancel(t.Context()), w.repo.id, w.repo.generation)
	if err != nil {
		t.Fatal(err)
	}
	return packs
}

// fsck lets Git check all packs and refs in object storage.
func (w *twin) fsck(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "", "init", "-q", "--bare")
	for i, p := range w.packs(t) {
		name := filepath.Join(dir, "objects/pack", fmt.Sprintf("pack-%d", i))
		for key, ext := range map[string]string{p.PackKey: ".pack", p.IdxKey: ".idx"} {
			if err := os.WriteFile(name+ext, content(t, w.bucket, key), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		git(t, dir, "", "verify-pack", name+".pack")
	}
	refs, err := w.objects.RefIDs(t.Context(), "refs/")
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range refs {
		git(t, dir, "", "update-ref", name, id)
	}
	git(t, dir, "", "fsck", "--full", "--strict")
}
