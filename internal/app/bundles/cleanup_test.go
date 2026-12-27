package bundles

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

func (e *env) keep(n string) {
	e.Helper()
	if err := e.svc.settings.Set(e.Context(), domain.SettingActor{}, map[string]string{domain.SettingWebBundleKeepUnpromoted: n}); err != nil {
		e.Fatal(err)
	}
}

// buildOf uploads a build of an app, a minute after the one before.
func (e *env) buildOf(app, job string, contents ...string) *combinev1.WebBundleReceipt {
	e.Helper()
	e.advance(time.Minute)
	req := request(job, commitA, bundle(contents...))
	req.AppId, req.GameId = app, ""
	up := e.begin(req)
	if up.GetReceipt() != nil {
		return up.GetReceipt()
	}
	e.put(up.GetUploadId(), contents...)
	return e.complete(up.GetUploadId())
}

// cleanup checks which builds go, oldest first, and how much space that frees.
func (e *env) cleanup(dryRun bool, freed int64, want ...*combinev1.WebBundleReceipt) {
	e.Helper()
	done, err := e.svc.Cleanup(e.Context(), "sub-root", dryRun)
	if err != nil {
		e.Fatalf("cleanup: %v", err)
	}
	var got, wanted []string
	for _, r := range done.Removed {
		got = append(got, r.AppID+" "+r.Digest)
	}
	for _, r := range want {
		wanted = append(wanted, r.GetAppId()+" "+r.GetDigest())
	}
	if !slices.Equal(got, wanted) || done.Freed() != freed || done.DryRun != dryRun {
		e.Errorf("cleanup (dry run %t) = %v freeing %d, want %v freeing %d", dryRun, got, done.Freed(), wanted, freed)
	}
}

// stored checks whether a build can still be read in full.
func (e *env) stored(r *combinev1.WebBundleReceipt, want bool) {
	e.Helper()
	m, err := e.svc.Manifest(e.Context(), r.GetProjectId(), r.GetAppId(), r.GetDigest())
	if !want {
		wantCode(e, err, CodeNotFound)
		return
	}
	if err != nil {
		e.Errorf("build of job %s: %v", r.GetJobId(), err)
		return
	}
	for _, file := range m.GetFiles() {
		f, err := e.svc.OpenFile(e.Context(), r.GetProjectId(), r.GetAppId(), r.GetDigest(), file.GetPath())
		if err != nil {
			e.Errorf("file %s of job %s: %v", file.GetPath(), r.GetJobId(), err)
			continue
		}
		_ = f.Close()
	}
}

func TestCleanupKeepsPromotedAndNewest(t *testing.T) {
	onStores(t, func(e *env) {
		e.keep("2")
		var b []*combinev1.WebBundleReceipt
		for i := range 6 {
			b = append(b, e.buildOf("app_1", fmt.Sprintf("job%d", i), fmt.Sprintf("build%d", i)))
		}
		other := e.buildOf("app_2", "job", "other1")
		// b[0] was live once, b[1] is live, b[2] is live on another channel.
		e.promote(target(b[0], "live", 0), 1)
		e.promote(target(b[1], "live", 1), 2)
		e.promote(target(b[2], "preview", 0), 1)

		// Nothing changes in a dry run.
		for range 2 {
			e.cleanup(true, 6, b[3])
		}
		e.stored(b[3], true)
		e.usage(42)
		e.files(7)
		if strings.Contains(e.logs.String(), "removed an old web bundle") {
			t.Errorf("a dry run logged a removal: %s", e.logs)
		}

		e.cleanup(false, 6, b[3])
		e.logged("removed an old web bundle", "prj_1", "app_1", b[3].GetDigest(), `"freed_bytes":6`, "sub-root")
		e.stored(b[3], false)
		for _, r := range []*combinev1.WebBundleReceipt{b[0], b[1], b[2], b[4], b[5], other} {
			e.stored(r, true)
		}
		e.usage(36)
		e.files(6)
		e.cleanup(false, 0)

		_, err := e.svc.Promote(t.Context(), target(b[3], "live", 2), "flow")
		wantCode(t, err, CodeNoReceipt)
		e.promote(target(b[0], "live", 2), 3)
		// Its job may upload it again.
		e.stored(e.buildOf("app_1", "job3", "build3"), true)
	})
}

func TestCleanupKeepsTwentyByDefault(t *testing.T) {
	onStores(t, func(e *env) {
		var b []*combinev1.WebBundleReceipt
		for i := range 22 {
			b = append(b, e.buildOf("app_1", fmt.Sprintf("job%d", i), fmt.Sprintf("build%02d", i)))
		}
		e.cleanup(false, 14, b[0], b[1])
		// Uploading an old build again makes it the newest.
		b = append(b, e.buildOf("app_1", "again", "build02"), e.buildOf("app_1", "new", "build99"))
		e.cleanup(false, 7, b[3])
		e.stored(b[2], true)
	})
}

func TestCleanupKeepsSharedFiles(t *testing.T) {
	onStores(t, func(e *env) {
		e.keep("1")
		old := e.buildOf("app_1", "job1", "engine", "level1", "sound")
		// The same bundle, live in another app of the project.
		both := e.buildOf("app_1", "job2", "both")
		twin := e.buildOf("app_2", "job", "both")
		e.promote(target(twin, "live", 0), 1)
		newest := e.buildOf("app_1", "job3", "engine", "level2")
		// An upload in progress counts on a stored file without sending it.
		req := request("job4", commitB, bundle("sound", "level3"))
		req.AppId, req.GameId = "app_1", ""
		up := e.begin(req)
		e.missing(up, "level3")

		e.cleanup(true, 6, old, both)
		e.cleanup(false, 6, old, both)
		e.stored(old, false)
		e.stored(both, false)
		e.stored(twin, true)
		e.stored(newest, true)
		if left, err := filepath.Glob(e.disk.ObjectPath("prj_1", sum("level1"))); err != nil || len(left) != 0 {
			t.Errorf("the file that only the old build used = %v, %v", left, err)
		}

		e.put(up.GetUploadId(), "level3")
		e.stored(e.complete(up.GetUploadId()), true)
	})
}

// An upload of the very bundle that goes can still finish.
func TestCleanupDuringUploadOfSameBundle(t *testing.T) {
	onStores(t, func(e *env) {
		e.keep("1")
		old := e.buildOf("app_1", "job1", "one", "two")
		e.buildOf("app_1", "job2", "three")
		req := request("job3", commitB, bundle("one", "two"))
		req.AppId, req.GameId = "app_1", ""
		up := e.begin(req)
		e.missing(up)
		e.cleanup(false, 0, old)
		e.stored(e.complete(up.GetUploadId()), true)
	})
}

// An unusable number must not fall back to one that removes more.
func TestCleanupRefusesInvalidSetting(t *testing.T) {
	onStores(t, func(e *env) {
		if err := e.store.SetSetting(t.Context(), domain.SettingWebBundleKeepUnpromoted, "0"); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Cleanup(t.Context(), "schedule", false); err == nil {
			t.Error("cleanup with an invalid setting succeeded")
		}
	})
}
