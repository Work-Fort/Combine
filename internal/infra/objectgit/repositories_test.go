package objectgit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/objectstore"
)

func checkErr(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s: %v; want %v", what, got, want)
	}
}

func TestRepositoryLifecycle(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		h := newHistory(t, 70, 10)
		w := newTwin(t, st, h.dir, nil)
		repos := w.repos

		if ok, err := repos.Exists("team/app"); err != nil || !ok {
			t.Errorf("exists: %v, %v", ok, err)
		}
		if ok, err := repos.Exists("team/none"); err != nil || ok {
			t.Errorf("another exists: %v, %v", ok, err)
		}
		_, err := repos.Open("team/none")
		checkErr(t, "open none", err, domain.ErrRepoNotFound)
		checkErr(t, "open none", err, fs.ErrNotExist)
		_, err = repos.Create(ctx, "team/none", "")
		checkErr(t, "create without a record", err, domain.ErrRepoNotFound)
		if _, err := repos.Create(ctx, "team/app", "nonsense"); err == nil {
			t.Error("a wrong ref format was accepted")
		}

		// The size is that of the files.
		var stored int64
		if err := w.bucket.ListPrefix(ctx, "fort/", func(o domain.ObjectInfo) error { stored += o.Size; return nil }); err != nil {
			t.Fatal(err)
		}
		if size, err := repos.Size(ctx, "team/app"); err != nil || size != stored {
			t.Errorf("size = %d, %v; stored are %d", size, err, stored)
		}

		_, err = repos.LastModified("team/app")
		checkErr(t, "no time", err, fs.ErrNotExist)
		at := time.UnixMilli(1700000000123)
		if err := repos.SetLastModified("team/app", at); err != nil {
			t.Error(err)
		}
		if got, err := repos.LastModified("team/app"); err != nil || !got.Equal(at) {
			t.Errorf("time = %v, %v", got, err)
		}
		if err := w.objects.SetLFSURL(ctx, "https://lfs.example.com"); err != nil {
			t.Error(err)
		}
		if url, err := w.objects.LFSURL(); err != nil || url != "https://lfs.example.com" {
			t.Errorf("LFS URL = %q, %v", url, err)
		}
		if err := w.objects.SetDefaultBranch("b3"); err != nil || w.objects.DefaultBranch() != "b3" {
			t.Errorf("default branch = %q, %v", w.objects.DefaultBranch(), err)
		}

		w.create(t, "team/other")
		checkErr(t, "rename onto another", repos.Rename("team/app", "team/other"), domain.ErrRepoExist)
		checkErr(t, "rename none", repos.Rename("team/none", "team/new"), domain.ErrRepoNotFound)
		if err := repos.Rename("team/app", "team/new"); err != nil {
			t.Fatal(err)
		}
		if ok, _ := repos.Exists("team/app"); ok {
			t.Error("the old name still exists")
		}
		renamed, err := repos.Open("team/new")
		if err != nil {
			t.Fatal(err)
		}
		if id, err := renamed.ResolveCommit(ctx, "main"); err != nil || id != h.commits[9] {
			t.Errorf("main of the renamed = %s, %v", id, err)
		}

		// Whoever still has it open can't write any more.
		packs := w.packs(t)
		if err := repos.Remove("team/new"); err != nil {
			t.Fatal(err)
		}
		if err := repos.Remove("team/new"); err != nil {
			t.Errorf("second removal: %v", err)
		}
		_, err = renamed.SquashBranches(ctx, "b2", "main", "", "late")
		if err == nil {
			t.Error("a removed repository was changed")
		}
		checkErr(t, "late ref", renamed.DeleteRefCAS(ctx, "refs/heads/b2", h.commits[2]), domain.ErrGitRepoDeleted)
		if ok, _ := repos.Exists("team/new"); ok {
			t.Error("it exists after the removal")
		}
		queued := map[string]bool{}
		list, err := st.ListObjectDeletions(ctx, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range list {
			queued[d.StorageKey] = true
		}
		for _, p := range packs {
			if !queued[p.PackKey] || !queued[p.IdxKey] {
				t.Errorf("pack %s isn't queued for deletion", p.ID)
			}
		}

		// A new one with the name has nothing of it.
		if err := st.DeleteRepoByName(ctx, "team/new"); err != nil {
			t.Fatal(err)
		}
		again := w.create(t, "team/new")
		if again.id == w.repo.id {
			t.Error("the ID is used again")
		}
		if refs, err := again.RefIDs(ctx, "refs/"); err != nil || len(refs) != 0 {
			t.Errorf("refs of the new one: %v, %v", refs, err)
		}
		if again.HasCommit(ctx, h.commits[9]) {
			t.Error("the new one has a commit of the old one")
		}
	})
}

func TestEmptyRepository(t *testing.T) {
	w := &twin{bucket: objectstore.NewMemory(), store: memoryStore(t)}
	w.repos = NewRepositories(testEngine(t, w.bucket, nil), w.store)
	r := w.create(t, "empty")
	ctx := t.Context()
	if r.DefaultBranch() != "main" {
		t.Errorf("default branch = %q", r.DefaultBranch())
	}
	_, err := r.ResolveCommit(ctx, "HEAD")
	checkErr(t, "HEAD", err, domain.ErrRevisionNotExist)
	_, err = Revisions{Repos: w.repos}.ResolveRef(ctx, "empty", "")
	checkErr(t, "default ref", err, domain.ErrRevisionNotExist)
	if _, err := r.LatestCommitTime(); err == nil {
		t.Error("it has a latest commit")
	}
	if size, err := w.repos.Size(ctx, "empty"); err != nil || size != 0 {
		t.Errorf("size = %d, %v", size, err)
	}
}

func TestRefUpdates(t *testing.T) {
	h := newHistory(t, 71, 10)
	w := newTwin(t, memoryStore(t), h.dir, nil)
	ctx := t.Context()
	tree := strings.TrimSpace(git(t, w.disk.Path, "", "rev-parse", "main^{tree}"))
	for _, c := range []struct{ name, ref, to, from string }{
		{"stale", "refs/heads/b1", h.commits[5], h.commits[2]},
		{"move", "refs/heads/b1", h.commits[5], h.commits[1]},
		{"create", "refs/heads/new", h.commits[5], domain.ZeroOID},
		{"create again", "refs/heads/new", h.commits[6], domain.ZeroOID},
		{"below a ref", "refs/heads/new/x", h.commits[6], domain.ZeroOID},
		{"missing object", "refs/heads/y", missingID, domain.ZeroOID},
		{"tree as a branch", "refs/heads/y", tree, domain.ZeroOID},
		{"tree as a tag", "refs/tags/y", tree, domain.ZeroOID},
	} {
		_, _ = both(t, w, c.name, func(g domain.GitRepository) (string, error) {
			if err := g.UpdateRefCAS(ctx, c.ref, c.to, c.from); err != nil {
				return "", err
			}
			return g.RefID(c.ref)
		})
	}
	for _, c := range []struct{ name, ref, from string }{
		{"stale", "refs/heads/new", h.commits[1]}, {"no old", "refs/heads/new", ""}, {"delete", "refs/heads/new", h.commits[5]}, {"gone", "refs/heads/new", h.commits[5]},
	} {
		_, _ = both(t, w, "delete "+c.name, func(g domain.GitRepository) (bool, error) { return true, g.DeleteRefCAS(ctx, c.ref, c.from) })
	}
}

func TestLFSPointersLikeOnDisk(t *testing.T) {
	f := newFixture(t, 2)
	pointer := func(c string) string {
		return "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat(c, 64) + "\nsize 12\n"
	}
	f.write(t, "a.bin", pointer("a"))
	f.write(t, "dir/a-again.bin", pointer("a"))
	git(t, f.dir, "", "add", ".")
	git(t, f.dir, "", "commit", "-q", "-m", "pointers")
	f.write(t, "a.bin", pointer("b"))
	f.write(t, "broken", "version https://git-lfs.github.com/spec/v1\noid sha256:x\n")
	git(t, f.dir, "", "commit", "-q", "-am", "changed")
	dir := t.TempDir()
	git(t, dir, "", "clone", "-q", "--bare", f.dir, "team/app.git")
	w := newTwin(t, memoryStore(t), dir, nil)
	found, err := both(t, w, "pointers", func(g domain.GitRepository) ([]string, error) {
		var oids []string
		err := g.EachLFSPointer(t.Context(), func(p domain.LFSPointer) error { oids = append(oids, p.Oid); return nil })
		slices.Sort(oids)
		return oids, err
	})
	if err != nil || len(found) != 2 {
		t.Errorf("found %v, %v", found, err)
	}
	stop := errors.New("stop")
	checkErr(t, "stopped", w.objects.EachLFSPointer(t.Context(), func(domain.LFSPointer) error { return stop }), stop)
}

// mergeTwin has the branches main and topic, which merge cleanly.
func mergeTwin(t *testing.T, quota domain.QuotaStore) *twin {
	t.Helper()
	f := newFixture(t, 2)
	git(t, f.dir, "", "checkout", "-q", "-b", "topic")
	f.write(t, "topic.txt", "topic\n")
	git(t, f.dir, "", "add", ".")
	git(t, f.dir, "", "commit", "-q", "-m", "topic")
	git(t, f.dir, "", "checkout", "-q", "main")
	f.write(t, "main.txt", "main\n")
	git(t, f.dir, "", "add", ".")
	git(t, f.dir, "", "commit", "-q", "-m", "main")
	dir := t.TempDir()
	git(t, dir, "", "clone", "-q", "--bare", f.dir, "team/app.git")
	w := newTwin(t, memoryStore(t), dir, nil)
	if quota != nil {
		w.repos.engine.quota = quota
	}
	return w
}

func (w *twin) branch(t *testing.T, name string) string {
	t.Helper()
	id, err := w.objects.RefID("refs/heads/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Each request to the object store fails once, before and after it had its effect. Either
// the merge is done, or nothing of it is left.
func TestMergeFaults(t *testing.T) {
	broken := errors.New("broken")
	for _, op := range []objectstore.Op{objectstore.OpPut, objectstore.OpHead} {
		for nth := range 4 {
			for _, lost := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %d %v", op, nth, lost), func(t *testing.T) {
					quota := objectstore.NewQuota(1 << 20)
					w := mergeTwin(t, quota)
					base := w.branch(t, "main")
					seen, hit := 0, false
					w.bucket.OnRequest = func(o objectstore.Op, key string) objectstore.Fault {
						if o != op {
							return objectstore.Fault{}
						}
						seen++
						if seen-1 != nth {
							return objectstore.Fault{}
						}
						hit = true
						if lost {
							return objectstore.Fault{Lost: broken}
						}
						return objectstore.Fault{Before: broken}
					}
					res, err := w.objects.MergeBranches(t.Context(), "main", "topic", "", "m")
					w.bucket.OnRequest = nil
					if !hit && nth < 2 {
						t.Error("there was no such request")
					}
					if op == objectstore.OpPut && lost && err != nil {
						t.Errorf("a lost answer: %v", err)
					}
					if err == nil && w.branch(t, "main") != res.MergeCommit || err != nil && w.branch(t, "main") != base {
						t.Errorf("main is at %s after %v", w.branch(t, "main"), err)
					}
					packs := w.packs(t)
					if want := map[bool]int{true: 2, false: 1}[err == nil]; len(packs) != want {
						t.Errorf("%d packs after %v", len(packs), err)
					}
					used, reserved := quota.Usage()
					if reserved != 0 || (used != 0) != (err == nil) {
						t.Errorf("used %d, reserved %d after %v", used, reserved, err)
					}
					w.checkClean(t)
					w.fsck(t)
				})
			}
		}
	}
}

// racingStore does something right before the refs are changed, or loses the answer.
type racingStore struct {
	domain.Store
	before func()
	lose   error
}

func (s *racingStore) Transaction(ctx context.Context, fn func(domain.Store) error) error {
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
	err := s.Store.Transaction(ctx, fn)
	if lose := s.lose; lose != nil && err == nil {
		s.lose = nil
		return lose
	}
	return err
}

func TestMergeRaces(t *testing.T) {
	type merge func(g domain.GitRepository, headSHA string) (*domain.MergeResult, error)
	ways := map[string]merge{
		"merge": func(g domain.GitRepository, sha string) (*domain.MergeResult, error) {
			return g.MergeBranches(context.Background(), "main", "topic", sha, "m")
		},
		"squash": func(g domain.GitRepository, sha string) (*domain.MergeResult, error) {
			return g.SquashBranches(context.Background(), "main", "topic", sha, "m")
		},
		"rebase": func(g domain.GitRepository, sha string) (*domain.MergeResult, error) {
			return g.RebaseBranches(context.Background(), "main", "topic", sha)
		},
	}
	for name, way := range ways {
		t.Run(name, func(t *testing.T) {
			quota := objectstore.NewQuota(1 << 20)
			w := mergeTwin(t, quota)
			base, head := w.branch(t, "main"), w.branch(t, "topic")
			older, err := w.objects.ResolveCommit(t.Context(), "main^")
			if err != nil {
				t.Fatal(err)
			}
			move := func(branch, from, to string) {
				if err := w.objects.UpdateRefCAS(context.Background(), "refs/heads/"+branch, to, from); err != nil {
					t.Error(err)
				}
			}
			var moved *domain.HeadMovedError

			_, err = both(t, w, "head elsewhere", func(g domain.GitRepository) (*domain.MergeResult, error) { return way(g, base) })
			if !errors.As(err, &moved) || moved.Actual != head {
				t.Errorf("head elsewhere: %v", err)
			}

			st := &racingStore{Store: w.store}
			racing := &Repository{s: &Repositories{engine: w.repos.engine, store: st, now: time.Now}, id: w.repo.id, generation: w.repo.generation}
			st.before = func() { move("main", base, older) }
			_, err = way(racing, head)
			checkErr(t, "base moved", err, domain.ErrRefConflict)
			if errors.As(err, &moved) {
				t.Errorf("base moved: %v", err)
			}
			move("main", older, base)

			st.before = func() { move("topic", head, older) }
			moved = nil
			_, err = way(racing, head)
			if !errors.As(err, &moved) || moved.Actual != older || moved.Expected != head {
				t.Errorf("head moved: %v", err)
			}
			move("topic", older, head)
			if used, reserved := quota.Usage(); used != 0 || reserved != 0 {
				t.Errorf("used %d, reserved %d after failures", used, reserved)
			}
			if len(w.packs(t)) != 1 {
				t.Error("a failed merge left a pack")
			}
			w.checkClean(t)

			// The database made the change, but the answer got lost.
			st.lose = errors.New("connection lost")
			res, err := way(racing, head)
			if err != nil || w.branch(t, "main") != res.MergeCommit {
				t.Errorf("lost answer: %v", err)
			}
			w.checkClean(t)
			w.fsck(t)
		})
	}
}

func TestMergeOverQuota(t *testing.T) {
	quota := objectstore.NewQuota(100)
	w := mergeTwin(t, quota)
	base := w.branch(t, "main")
	_, err := w.objects.MergeBranches(t.Context(), "main", "topic", "", "m")
	checkErr(t, "merge", err, domain.ErrQuotaExceeded)
	if used, reserved := quota.Usage(); used != 0 || reserved != 0 || w.branch(t, "main") != base {
		t.Errorf("used %d, reserved %d", used, reserved)
	}
	w.checkClean(t)
}

// Of merges into the same branch at the same time, each is either there or refused.
func TestConcurrentMerges(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		h := newHistory(t, 72, 20)
		w := newTwin(t, st, h.dir, nil)
		ctx := t.Context()
		// The same merge, in the same second, makes the same objects.
		w.repos.now = func() time.Time { return time.Unix(1800000000, 0) }
		setBranches(t, w, map[string]string{"target": h.commits[0], "topic": h.commits[19]})
		results := make([]*domain.MergeResult, 8)
		var wg sync.WaitGroup
		for i := range results {
			wg.Go(func() {
				res, err := w.objects.SquashBranches(ctx, "target", "topic", "", fmt.Sprint("m", i%2))
				if err != nil && !errors.Is(err, domain.ErrRefConflict) {
					t.Error(err)
				}
				results[i] = res
			})
		}
		wg.Wait()
		log, err := w.objects.CommitLog(ctx, []string{"target"}, "", 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		in := map[string]bool{}
		for _, c := range log {
			in[c.SHA] = true
		}
		done := 0
		for _, r := range results {
			if r != nil {
				done++
				if !in[r.MergeCommit] {
					t.Errorf("%s was merged and is gone", r.MergeCommit)
				}
			}
		}
		if done == 0 {
			t.Error("none worked")
		}
		w.checkClean(t)
		w.fsck(t)
	})
}
