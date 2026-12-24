package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/storage"
)

// lfsSource serves contents by object ID.
type lfsSource struct {
	lfs.Client
	contents  map[string]string
	downloads int
}

func (s *lfsSource) Download(_ context.Context, ps []lfs.Pointer, cb lfs.DownloadCallback) error {
	for _, p := range ps {
		s.downloads++
		if err := cb(p, io.NopCloser(strings.NewReader(s.contents[p.Oid])), nil); err != nil {
			return err
		}
	}
	return nil
}

// newLFSTestRepo returns a backend with the repository "app", which has count LFS
// pointers, and sources with the right and with wrong contents.
func newLFSTestRepo(t *testing.T, count int) (be *Backend, repo domain.Repo, strg *storage.LocalStorage, good, bad *lfsSource) {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dir := t.TempDir()
	be = New(t.Context(), st, BackendConfig{
		RepoDir: filepath.Join(dir, "repos"), DataDir: dir, GitRefFormat: git.RefFormatFiles,
	}, log.New(io.Discard))
	r, err := be.CreateRepository(t.Context(), "app", nil, domain.RepoOptions{})
	if err != nil {
		t.Fatal(err)
	}

	good, bad = &lfsSource{contents: map[string]string{}}, &lfsSource{contents: map[string]string{}}
	work := t.TempDir()
	runTestGit(t, work, "init", "-b", "main")
	for i := range count {
		content := fmt.Sprintf("content %02d", i)
		p, err := lfs.GeneratePointer(strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		good.contents[p.Oid], bad.contents[p.Oid] = content, "another "+content[8:]
		if err := os.WriteFile(filepath.Join(work, strconv.Itoa(i)), []byte(p.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runTestGit(t, work, "add", ".")
	runTestGit(t, work, "commit", "-m", "pointers")
	runTestGit(t, work, "push", filepath.Join(dir, "repos", "app.git"), "main")
	return be, *r, storage.NewLocalStorage(filepath.Join(dir, "lfs", strconv.FormatInt(r.ID, 10))), good, bad
}

func objectName(oid string) string {
	return path.Join("objects", lfs.Pointer{Oid: oid}.RelativePath())
}

func putFile(t *testing.T, strg storage.Storage, name, content string) {
	t.Helper()
	if _, err := strg.Put(name, strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
}

// Objects are downloaded in batches of 20, and the last batch can be smaller.
func TestStoreRepoMissingLFSObjects(t *testing.T) {
	for _, count := range []int{1, 19, 20, 21} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			be, repo, strg, good, bad := newLFSTestRepo(t, count)
			if err := be.StoreRepoMissingLFSObjects(t.Context(), "app", bad); !errors.Is(err, lfs.ErrContentMismatch) {
				t.Errorf("wrong content: %v", err)
			}
			if objs, err := be.store.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 0 {
				t.Errorf("recorded %d objects, %v", len(objs), err)
			}
			if files, err := strg.List("objects"); err != nil || len(files) != 0 {
				t.Errorf("stored %v, %v", files, err)
			}

			// The second run has nothing left to download.
			for range 2 {
				if err := be.StoreRepoMissingLFSObjects(t.Context(), "app", good); err != nil {
					t.Fatal(err)
				}
			}
			if objs, err := be.store.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != count || good.downloads != count {
				t.Errorf("recorded %d objects after %d downloads, %v", len(objs), good.downloads, err)
			}
			for oid, content := range good.contents {
				if p, _, err := lfs.HashObject(strg, objectName(oid)); err != nil || p.Oid != oid || p.Size != int64(len(content)) {
					t.Errorf("%s: stored %+v, %v", oid, p, err)
				}
			}
		})
	}
}

// scanGoroutines returns the stacks of the goroutines that belong to an LFS scan.
func scanGoroutines() []string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	var scans []string
	for stack := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(stack, "lfs.SearchPointerBlobs") {
			scans = append(scans, stack)
		}
	}
	return scans
}

// A failed download ends the scan, which still has pointers to deliver.
func TestStoreRepoMissingLFSObjectsStopsScan(t *testing.T) {
	be, _, _, _, bad := newLFSTestRepo(t, 60)
	if err := be.StoreRepoMissingLFSObjects(t.Context(), "app", bad); !errors.Is(err, lfs.ErrContentMismatch) {
		t.Fatalf("wrong content: %v", err)
	}
	// A goroutine can show up for a moment after its last statement.
	var left []string
	for range 100 {
		if left = scanGoroutines(); len(left) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%d goroutines left:\n%s", len(left), strings.Join(left, "\n\n"))
}

// A file without a row is recorded only if its content is right. A bad one moves
// aside and is downloaded again.
func TestStoreRepoMissingLFSObjectsChecksUnrecordedFiles(t *testing.T) {
	be, repo, strg, good, bad := newLFSTestRepo(t, 2)
	var badOid string
	for oid, content := range good.contents {
		if badOid == "" {
			badOid, content = oid, bad.contents[oid]
		}
		putFile(t, strg, objectName(oid), content)
	}
	if err := be.StoreRepoMissingLFSObjects(t.Context(), "app", good); err != nil {
		t.Fatal(err)
	}
	if good.downloads != 1 {
		t.Errorf("%d downloads, want 1", good.downloads)
	}
	if objs, err := be.store.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 2 {
		t.Errorf("recorded %d objects, %v", len(objs), err)
	}
	if p, _, err := lfs.HashObject(strg, objectName(badOid)); err != nil || p.Oid != badOid {
		t.Errorf("stored %+v, %v", p, err)
	}
	if aside, err := strg.List("corrupt"); err != nil || len(aside) != 1 || !strings.Contains(aside[0], badOid) {
		t.Errorf("moved aside: %v, %v", aside, err)
	}
}

func TestVerifyLFSObjects(t *testing.T) {
	be, repo, strg, good, _ := newLFSTestRepo(t, 5)
	if err := be.StoreRepoMissingLFSObjects(t.Context(), "app", good); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	verify := func(repair bool) (int, map[string]LFSProblem) {
		t.Helper()
		problems := map[string]LFSProblem{}
		n, err := be.VerifyLFSObjects(ctx, "app", repair, func(p LFSProblem) { problems[p.Name] = p })
		if err != nil {
			t.Fatal(err)
		}
		return n, problems
	}
	if n, problems := verify(false); n != 5 || len(problems) != 0 {
		t.Fatalf("good objects: checked %d, %v", n, problems)
	}

	oids := slices.Sorted(maps.Keys(good.contents))
	corrupt, missing, wrongSize, unrecorded := oids[0], oids[1], oids[2], oids[3]
	putFile(t, strg, objectName(corrupt), "damaged")
	if err := strg.Delete(objectName(missing)); err != nil {
		t.Fatal(err)
	}
	for _, oid := range []string{wrongSize, unrecorded} {
		if err := be.store.DeleteLFSObjectByOid(ctx, repo.ID, oid); err != nil {
			t.Fatal(err)
		}
	}
	if err := be.store.CreateLFSObject(ctx, repo.ID, wrongSize, 12345); err != nil {
		t.Fatal(err)
	}
	stray := strings.Repeat("0", 64)
	putFile(t, strg, objectName(stray), "bad and without a row")

	want := []string{corrupt, missing, wrongSize, stray}
	slices.Sort(want)
	recorded := func(oid string) int64 {
		obj, err := be.store.GetLFSObjectByOid(ctx, repo.ID, oid)
		if errors.Is(err, domain.ErrNotFound) {
			return -1
		}
		if err != nil {
			t.Fatal(err)
		}
		return obj.Size
	}

	// Without repair nothing changes, so the second run finds the same.
	for range 2 {
		n, problems := verify(false)
		if got := slices.Sorted(maps.Keys(problems)); n != 6 || !slices.Equal(got, want) {
			t.Fatalf("checked %d, problems = %v", n, problems)
		}
		for _, p := range problems {
			if p.Repaired || p.Repair != "" {
				t.Errorf("repaired without being asked: %+v", p)
			}
		}
	}
	if aside, err := strg.List("corrupt"); err != nil || len(aside) != 0 {
		t.Errorf("moved aside without being asked: %v, %v", aside, err)
	}
	if recorded(corrupt) < 0 || recorded(missing) < 0 || recorded(wrongSize) != 12345 {
		t.Error("rows changed without being asked")
	}

	_, problems := verify(true)
	if len(problems) != len(want) {
		t.Errorf("problems = %v", problems)
	}
	for _, p := range problems {
		if !p.Repaired {
			t.Errorf("not repaired: %+v", p)
		}
	}
	if recorded(corrupt) != -1 || recorded(missing) != -1 || recorded(wrongSize) != int64(len(good.contents[wrongSize])) {
		t.Errorf("recorded sizes: %d, %d, %d", recorded(corrupt), recorded(missing), recorded(wrongSize))
	}
	if aside, err := strg.List("corrupt"); err != nil || len(aside) != 2 {
		t.Errorf("moved aside: %v, %v", aside, err)
	}
	if n, problems := verify(false); n != 3 || len(problems) != 0 {
		t.Errorf("after repair: checked %d, %v", n, problems)
	}

	// The two lost objects can be stored again.
	good.downloads = 0
	if err := be.StoreRepoMissingLFSObjects(ctx, "app", good); err != nil || good.downloads != 2 {
		t.Errorf("%d downloads, %v", good.downloads, err)
	}
	if n, problems := verify(false); n != 5 || len(problems) != 0 {
		t.Errorf("in the end: checked %d, %v", n, problems)
	}
}
