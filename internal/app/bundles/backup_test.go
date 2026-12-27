package bundles

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
)

func (e *env) sync() {
	e.Helper()
	if err := e.svc.syncPromoted(e.Context()); err != nil {
		e.Fatalf("sync: %v", err)
	}
}

// inBackup checks that the promoted folder has exactly these builds and files,
// and that the files take no extra space.
func (e *env) inBackup(builds []*combinev1.WebBundleReceipt, contents ...string) {
	e.Helper()
	var want, got []string
	for _, b := range builds {
		path := e.disk.PromotedIndexPath(b.GetProjectId(), b.GetDigest())
		want = append(want, path)
		raw, err := os.ReadFile(path)
		var m combinev1.WebBundleManifest
		if err == nil {
			err = wire.Unmarshal(raw, &m)
		}
		if err != nil || Digest(&m) != b.GetDigest() {
			e.Errorf("index of %s: %v", b.GetDigest(), err)
		}
	}
	for _, c := range contents {
		path := e.disk.PromotedObjectPath("prj_1", sum(c))
		want = append(want, path)
		a, errA := os.Stat(path)
		b, errB := os.Stat(e.disk.ObjectPath("prj_1", sum(c)))
		if errA != nil || errB != nil || !os.SameFile(a, b) {
			e.Errorf("%q is not a hard link: %v, %v", c, errA, errB)
		}
	}
	err := filepath.WalkDir(e.disk.PromotedDir(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			got = append(got, path)
		}
		return err
	})
	slices.Sort(want)
	slices.Sort(got)
	if err != nil || !slices.Equal(got, want) {
		e.Errorf("backup has %q, %v; want %q", got, err, want)
	}
}

func (e *env) opens(r *combinev1.WebBundleReceipt, contents ...string) {
	e.Helper()
	for i, c := range contents {
		f, err := e.svc.OpenFile(e.Context(), r.GetProjectId(), r.GetAppId(), r.GetDigest(), bundle(contents...).GetFiles()[i].GetPath())
		if err != nil {
			e.Errorf("open %q: %v", c, err)
			continue
		}
		got, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil || string(got) != c {
			e.Errorf("read %q, %v; want %q", got, err, c)
		}
	}
}

type receipts = []*combinev1.WebBundleReceipt

func TestBackupFollowsPromotions(t *testing.T) {
	onStores(t, func(e *env) {
		a, b, c := e.build("job1", commitA, "a", "shared"), e.build("job2", commitB, "b", "shared"), e.build("job3", commitA, "c")
		same := e.build("job4", commitB, "c") // the files of c from another commit
		e.sync()                              // nothing is promoted

		e.promote(target(a, "live", 0), 1)
		e.sync()
		e.inBackup(receipts{a}, "a", "shared")

		e.promote(target(b, "live", 1), 2)
		e.sync()
		e.inBackup(receipts{a, b}, "a", "b", "shared")

		// The build before the last one leaves; the file it shared stays.
		e.promote(target(c, "live", 2), 3)
		e.sync()
		e.inBackup(receipts{b, c}, "b", "c", "shared")

		// The one to roll back to is a different build, not only a different commit.
		e.promote(target(same, "live", 3), 4)
		e.sync()
		e.inBackup(receipts{b, c}, "b", "c", "shared")

		// Other channels count too.
		e.promote(target(a, "preview", 0), 1)
		e.sync()
		e.inBackup(receipts{a, b, c}, "a", "b", "c", "shared")

		// Rolling back keeps the build that was live.
		e.promote(target(b, "live", 4), 5)
		e.sync()
		e.inBackup(receipts{a, b, c}, "a", "b", "c", "shared")
	})
}

func TestBackupRepairsItself(t *testing.T) {
	onStores(t, func(e *env) {
		a := e.build("job1", commitA, "one", "two", "three")
		e.promote(target(a, "live", 0), 1)
		e.sync()

		if err := os.Remove(e.disk.PromotedObjectPath("prj_1", sum("one"))); err != nil {
			t.Fatal(err)
		}
		// Other files instead of links, leftovers and a damaged index.
		for path, content := range map[string]string{
			e.disk.PromotedObjectPath("prj_1", sum("two")):            "tw",
			e.disk.PromotedObjectPath("prj_1", sum("three")) + ".tmp": "x",
			e.disk.PromotedObjectPath("prj_1", sum("stale")):          "stale",
			e.disk.PromotedIndexPath("prj_1", a.GetDigest()):          "{",
		} {
			_ = os.Remove(path)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		e.sync()
		e.inBackup(receipts{a}, "one", "two", "three")
		e.opens(a, "one", "two", "three")
	})
}

// With only the promoted folder and the database, the live builds open and can
// be rolled back.
func TestRestoreFromBackup(t *testing.T) {
	onStores(t, func(e *env) {
		a, b := e.build("job1", commitA, "a", "shared"), e.build("job2", commitB, "b", "shared")
		e.build("job3", commitA, "never promoted")
		e.promote(target(a, "live", 0), 1)
		e.promote(target(b, "live", 1), 2)
		e.sync()

		// A backup is a copy, not links.
		backup := filepath.Join(t.TempDir(), "backup")
		if err := os.CopyFS(backup, os.DirFS(e.disk.PromotedDir())); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{string(e.disk), e.disk.PromotedDir()} {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.CopyFS(e.disk.PromotedDir(), os.DirFS(backup)); err != nil {
			t.Fatal(err)
		}

		e.sync()
		e.inBackup(receipts{a, b}, "a", "b", "shared")
		e.files(3)
		e.opens(b, "b", "shared")
		e.promote(target(a, "live", 2), 3)
		e.opens(a, "a", "shared")
		// The build that was not backed up can be uploaded again.
		e.missing(e.begin(request("job9", commitB, bundle("never promoted"))), "never promoted")
	})
}

func TestRestoreRefusesDamagedBackup(t *testing.T) {
	onStores(t, func(e *env) {
		a := e.build("job1", commitA, "good", "evil")
		e.promote(target(a, "live", 0), 1)
		e.sync()
		if err := os.RemoveAll(string(e.disk)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(e.disk.PromotedObjectPath("prj_1", sum("evil")), []byte("EVIL"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.syncPromoted(e.Context()); err == nil {
			t.Error("a damaged file was accepted")
		}
		// The other file is back all the same.
		e.opens(a, "good")
		if _, err := e.svc.OpenFile(e.Context(), "prj_1", "app_1", a.GetDigest(), "f1"); err == nil {
			t.Error("the damaged file opens")
		}
	})
}

// Starting without the restored database must not empty the folder.
func TestBackupSurvivesEmptyDatabase(t *testing.T) {
	onStores(t, func(e *env) {
		path := e.disk.PromotedObjectPath("prj_1", sum("x"))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		e.sync()
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	})
}

// Run repairs the folder on start and follows promotions, which work even if the
// folder cannot be written.
func TestRunKeepsBackup(t *testing.T) {
	onStores(t, func(e *env) {
		a, b, c := e.build("job1", commitA, "a"), e.build("job2", commitB, "b"), e.build("job3", commitB, "c")
		// Run is not there yet to follow this one.
		e.promote(target(a, "live", 0), 1)
		start := func() (stop func()) {
			ctx, cancel := context.WithCancel(e.Context())
			done := make(chan struct{})
			go func() { defer close(done); e.svc.Run(ctx) }()
			return func() { cancel(); <-done }
		}
		waitFor := func(r *combinev1.WebBundleReceipt) {
			t.Helper()
			for range 500 {
				if _, err := os.Stat(e.disk.PromotedIndexPath("prj_1", r.GetDigest())); err == nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("the build is not in the backup")
		}
		stop := start()
		waitFor(a)
		e.promote(target(b, "live", 1), 2)
		waitFor(b)
		stop()

		// A folder in place of the index makes every update fail.
		blocked := e.disk.PromotedIndexPath("prj_1", c.GetDigest())
		if err := os.Mkdir(blocked, 0o750); err != nil {
			t.Fatal(err)
		}
		stop = start()
		e.promote(target(c, "live", 2), 3)
		stop()
		e.opens(c, "c")
		if e.svc.updateBackup(e.Context()) {
			t.Error("the update did not fail")
		}
		e.logged("failed to update the backup folder", "error")

		if err := os.Remove(blocked); err != nil {
			t.Fatal(err)
		}
		stop = start()
		waitFor(c)
		stop()
		e.sync()
		e.inBackup(receipts{b, c}, "b", "c")
	})
}
