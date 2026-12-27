package backend

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

// recordSyncs replaces the poller's release sync with one that records the
// repositories it was asked to sync.
func (e *pollEnv) recordSyncs() func() []string {
	var mu sync.Mutex
	var names []string
	e.poller.sync = func(_ context.Context, name string) {
		mu.Lock()
		defer mu.Unlock()
		names = append(names, name)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(names)
	}
}

func (e *pollEnv) setSyncMode(mode string) {
	e.t.Helper()
	r := e.repo()
	r.UpstreamSyncMode = mode
	if err := e.be.store.UpdateRepo(e.t.Context(), r); err != nil {
		e.t.Fatal(err)
	}
}

// A new release syncs an auto repository right after the poll that saw it;
// releases that were history on the first poll and repeated sightings do not.
func TestUpstreamPoller_SyncsAutoRepoOnRelease(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		e.setSyncMode(domain.UpstreamSyncAuto)
		synced := e.recordSyncs()
		check := func(when string, want int) {
			t.Helper()
			if got := synced(); len(got) != want {
				t.Fatalf("%s: %d syncs %v, want %d", when, len(got), got, want)
			}
		}

		e.step(func() {
			e.g.tags["v1.0.0"] = "sha-1"
			e.g.release(100, "v1.0.0", -48*time.Hour)
		}, "release.published v1.0.0")
		check("backfill", 0)

		e.step(func() { e.g.issue(1, "open", 0) }, "issue.opened #1")
		check("other event", 0)

		e.step(func() {
			e.g.tags["v1.1.0"] = "sha-2"
			e.g.release(101, "v1.1.0", 0)
		}, "release.published v1.1.0")
		check("published", 1)
		if got := synced(); got[0] != "combine" {
			t.Fatalf("synced %v", got)
		}

		// The release is seen again within the poll overlap, but it is no
		// longer new.
		e.step(nil)
		check("repeat", 1)

		e.step(func() {
			r := e.g.run(1, "Release", "master", "sha-2", "completed", "success")
			for _, k := range []string{"created_at", "run_started_at", "updated_at"} {
				r[k] = e.g.ts(0)
			}
		}, "workflow_run.started", "workflow_run.completed=success", "release.ready v1.1.0")
		check("ready", 2)
	})
}

// Repositories whose sync mode is off or manual are never synced by the poller.
func TestUpstreamPoller_LeavesManualAndOffReposAlone(t *testing.T) {
	for _, mode := range []string{domain.UpstreamSyncOff, domain.UpstreamSyncManual, ""} {
		t.Run("mode="+mode, func(t *testing.T) {
			eachStore(t, func(t *testing.T, st domain.Store) {
				e := newPollEnv(t, st)
				e.setSyncMode(mode)
				synced := e.recordSyncs()
				e.step(nil)
				e.step(func() {
					e.g.tags["v1.1.0"] = "sha-2"
					e.g.release(101, "v1.1.0", 0)
				}, "release.published v1.1.0")
				if got := synced(); len(got) != 0 {
					t.Fatalf("synced %v", got)
				}
			})
		})
	}
}

// autoSyncEnv is a backend with one repository imported from a local
// HTTPS Git upstream.
type autoSyncEnv struct {
	t        *testing.T
	be       *Backend
	seedWork string
}

func newAutoSyncEnv(t *testing.T, mode string) *autoSyncEnv {
	t.Helper()
	ctx := t.Context()
	upstreamBare := filepath.Join(t.TempDir(), "upstream.git")
	if _, err := git.InitWithRefFormat(ctx, upstreamBare, true, domain.RefFormatFiles); err != nil {
		t.Fatal(err)
	}
	seedWork := filepath.Join(t.TempDir(), "seed")
	runTestGit(t, filepath.Dir(seedWork), "init", "-b", "main", seedWork)
	commitFile(t, seedWork, "README.md", "v1\n")
	runTestGit(t, seedWork, "tag", "v0.1.0")
	runTestGit(t, seedWork, "remote", "add", "origin", upstreamBare)
	runTestGit(t, seedWork, "push", "origin", "main", "v0.1.0")
	runTestGit(t, upstreamBare, "symbolic-ref", "HEAD", "refs/heads/main")

	tokenFile := filepath.Join(t.TempDir(), "gh-token")
	if err := os.WriteFile(tokenFile, []byte("ghp_secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	upstreamURL, caFile, _ := startTLSGitUpstream(t, upstreamBare, func() string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghp_secret"))
	})

	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dp := t.TempDir()
	be := New(ctx, st, BackendConfig{
		Ports:                testports.New(dp),
		DataDir:              dp,
		Settings:             tokenFileSettings(t, st, filepath.Dir(tokenFile), tokenFile),
		UpstreamAllowedHosts: []string{"127.0.0.1"},
		UpstreamAllowPrivate: true,
		UpstreamCACert:       caFile,
	}, log.Default())
	if _, _, err := be.ImportUpstreamRepository(ctx, "app", nil, ImportUpstreamRequest{
		Name:           "app",
		UpstreamURL:    upstreamURL,
		PublicBranches: []string{"main"},
		PublicTags:     []string{"v*"},
		SyncMode:       mode,
	}); err != nil {
		t.Fatalf("import: %v", err)
	}
	return &autoSyncEnv{t: t, be: be, seedWork: seedWork}
}

func commitFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "add", name)
	runTestGit(t, dir, "commit", "-m", "update "+name)
}

// release pushes a new commit on main and tags it upstream.
func (e *autoSyncEnv) release(tag string) {
	e.t.Helper()
	commitFile(e.t, e.seedWork, "README.md", tag+"\n")
	runTestGit(e.t, e.seedWork, "tag", tag)
	runTestGit(e.t, e.seedWork, "push", "origin", "main", tag)
}

func (e *autoSyncEnv) hasTag(tag string) bool {
	e.t.Helper()
	r, err := e.be.OpenRepo("app")
	if err != nil {
		e.t.Fatal(err)
	}
	tags, err := r.RefIDs(e.t.Context(), "refs/tags")
	if err != nil {
		e.t.Fatal(err)
	}
	_, ok := tags["refs/tags/"+tag]
	return ok
}

func (e *autoSyncEnv) repo() *domain.Repo {
	e.t.Helper()
	r, err := e.be.store.GetRepoByName(e.t.Context(), "app")
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func TestAutoSyncUpstream_SyncsAutoRepos(t *testing.T) {
	e := newAutoSyncEnv(t, domain.UpstreamSyncAuto)
	e.release("v0.2.0")
	if !e.be.AutoSyncUpstream(t.Context(), "app", AutoSyncSchedule) {
		t.Fatal("AutoSyncUpstream reported no successful sync")
	}
	if !e.hasTag("v0.2.0") {
		t.Fatal("v0.2.0 was not imported")
	}
	if r := e.repo(); r.UpstreamLastSyncStatus != "ok" || r.UpstreamLastSyncAt == nil {
		t.Fatalf("last sync = %q at %v", r.UpstreamLastSyncStatus, r.UpstreamLastSyncAt)
	}
}

func TestAutoSyncUpstream_LeavesManualAndOffReposAlone(t *testing.T) {
	for _, mode := range []string{domain.UpstreamSyncOff, domain.UpstreamSyncManual} {
		t.Run(mode, func(t *testing.T) {
			e := newAutoSyncEnv(t, mode)
			before := e.repo().UpstreamLastSyncAt
			e.release("v0.2.0")
			if e.be.AutoSyncUpstream(t.Context(), "app", AutoSyncRelease) {
				t.Fatal("AutoSyncUpstream synced a non-auto repository")
			}
			if e.hasTag("v0.2.0") {
				t.Fatal("v0.2.0 was imported")
			}
			if after := e.repo().UpstreamLastSyncAt; !after.Equal(*before) {
				t.Fatalf("last sync moved from %v to %v", before, after)
			}
		})
	}
}

// A failed sync is recorded in the repository's last sync status, and the next
// trigger tries again.
func TestAutoSyncUpstream_RecordsFailure(t *testing.T) {
	e := newAutoSyncEnv(t, domain.UpstreamSyncAuto)

	// Give Combine's main and the upstream's different commits, so main
	// cannot fast-forward.
	r, err := e.be.OpenRepo("app")
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "local")
	runTestGit(t, filepath.Dir(local), "clone", repoDir(r), local)
	commitFile(t, local, "local.txt", "local\n")
	runTestGit(t, repoDir(r), "fetch", local, "+main:refs/heads/main")
	e.release("v0.2.0")

	if e.be.AutoSyncUpstream(t.Context(), "app", AutoSyncSchedule) {
		t.Fatal("AutoSyncUpstream reported success for a diverged branch")
	}
	got := e.repo()
	if got.UpstreamLastSyncStatus != "error" || got.UpstreamLastSyncError == "" {
		t.Fatalf("last sync = %q, %q", got.UpstreamLastSyncStatus, got.UpstreamLastSyncError)
	}

	// Once the branches agree again, the next trigger succeeds.
	runTestGit(t, repoDir(r), "fetch", e.seedWork, "+main:refs/heads/main")
	if !e.be.AutoSyncUpstream(t.Context(), "app", AutoSyncSchedule) {
		t.Fatalf("retry failed: %q", e.repo().UpstreamLastSyncError)
	}
	if got := e.repo(); got.UpstreamLastSyncStatus != "ok" || got.UpstreamLastSyncError != "" || !e.hasTag("v0.2.0") {
		t.Fatalf("after retry: last sync = %q, %q", got.UpstreamLastSyncStatus, got.UpstreamLastSyncError)
	}
}
