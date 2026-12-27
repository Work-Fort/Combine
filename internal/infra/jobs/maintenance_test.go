package jobs

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
	gitutil "github.com/Work-Fort/Combine/internal/infra/gitutil"
	"github.com/Work-Fort/Combine/tests/testports"
)

func runGitMaintenanceTestCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

func TestRunRepoMaintenance_EmptyAndPopulated(t *testing.T) {
	emptyBare := filepath.Join(t.TempDir(), "empty.git")
	if _, err := gitpkg.InitWithRefFormat(t.Context(), emptyBare, true, domain.RefFormatReftable); err != nil {
		t.Fatalf("init empty bare repo: %v", err)
	}
	if err := maintain(t, emptyBare); err != nil {
		t.Fatalf("RunRepoMaintenance on empty repo: %v", err)
	}

	popBare := filepath.Join(t.TempDir(), "populated.git")
	if _, err := gitpkg.InitWithRefFormat(t.Context(), popBare, true, domain.RefFormatReftable); err != nil {
		t.Fatalf("init populated bare repo: %v", err)
	}
	work := filepath.Join(t.TempDir(), "work")
	runGitMaintenanceTestCmd(t, filepath.Dir(work), "init", "-b", "main", work)
	for i, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		runGitMaintenanceTestCmd(t, work, "add", name)
		runGitMaintenanceTestCmd(t, work, "commit", "-m", string(rune('a'+i)))
	}
	runGitMaintenanceTestCmd(t, work, "remote", "add", "origin", popBare)
	runGitMaintenanceTestCmd(t, work, "push", "origin", "main")

	if err := maintain(t, popBare); err != nil {
		t.Fatalf("RunRepoMaintenance on populated repo: %v", err)
	}

	// Expect commit-graph chain (or single file), multi-pack-index, and bitmap.
	cgChain := filepath.Join(popBare, "objects", "info", "commit-graphs", "commit-graph-chain")
	cgSingle := filepath.Join(popBare, "objects", "info", "commit-graph")
	if _, err1 := os.Stat(cgChain); err1 != nil {
		if _, err2 := os.Stat(cgSingle); err2 != nil {
			t.Fatalf("expected commit-graph to be written (%v / %v)", err1, err2)
		}
	}

	midx := filepath.Join(popBare, "objects", "pack", "multi-pack-index")
	if _, err := os.Stat(midx); err != nil {
		t.Fatalf("expected multi-pack-index: %v", err)
	}
	bitmaps, err := filepath.Glob(filepath.Join(popBare, "objects", "pack", "*.bitmap"))
	if err != nil || len(bitmaps) == 0 {
		t.Fatalf("expected MIDX bitmap file in objects/pack (err=%v, len=%d)", err, len(bitmaps))
	}
}

// TestFullCloneAfterMaintenance clones a repository with several packs, a
// multi-pack index and a bitmap. With pack.allowPackReuse=multi, git 2.47.3 (the
// version in the image) sends a broken pack for this layout. Git 2.56.1 does not,
// so there this test passes with any setting; TestServeGitConfigArgs checks the
// setting itself on every version.
func TestFullCloneAfterMaintenance(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "repo.git")
	work := filepath.Join(root, "work")
	if _, err := gitpkg.InitWithRefFormat(t.Context(), bare, true, domain.RefFormatReftable); err != nil {
		t.Fatalf("init bare repo: %v", err)
	}
	runGitMaintenanceTestCmd(t, root, "init", "-b", "main", work)

	// Each push adds enough objects to be kept as a pack and edits older files.
	// Those edits arrive as deltas against objects in earlier packs, so git adds
	// the base objects to the new pack and the packs overlap. Dates and pack
	// times are fixed so that every run gets the same objects and pack layout.
	rng := rand.New(rand.NewSource(2)) //nolint:gosec
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	seen := map[string]bool{}
	var files []string
	for round := range 5 {
		for i := range 120 {
			name := filepath.Join(work, fmt.Sprintf("d%d-r%d-%d", rng.Intn(6), round, i))
			var content strings.Builder
			for line := range 40 {
				fmt.Fprintf(&content, "%d %d %d %d\n", round, i, line, rng.Int63())
			}
			if err := os.WriteFile(name, []byte(content.String()), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
			files = append(files, name)
		}
		for _, i := range rng.Perm(len(files))[:40] {
			content, err := os.ReadFile(files[i])
			if err != nil {
				t.Fatalf("read %s: %v", files[i], err)
			}
			if err := os.WriteFile(files[i], fmt.Appendf(content, "edit %d\n", round), 0o644); err != nil {
				t.Fatalf("edit %s: %v", files[i], err)
			}
		}
		when := start.Add(time.Duration(round) * time.Minute)
		t.Setenv("GIT_AUTHOR_DATE", when.Format(time.RFC3339))
		t.Setenv("GIT_COMMITTER_DATE", when.Format(time.RFC3339))
		runGitMaintenanceTestCmd(t, work, "add", ".")
		runGitMaintenanceTestCmd(t, work, "commit", "-q", "-m", fmt.Sprintf("round %d", round))
		runGitMaintenanceTestCmd(t, work, "-c", "pack.threads=1", "push", "-q", bare, "main")

		packs, err := filepath.Glob(filepath.Join(bare, "objects", "pack", "*.pack"))
		if err != nil {
			t.Fatalf("glob packs: %v", err)
		}
		for _, pack := range packs {
			if !seen[pack] {
				seen[pack] = true
				if err := os.Chtimes(pack, when, when); err != nil {
					t.Fatalf("set pack time: %v", err)
				}
			}
		}
		if err := maintain(t, bare); err != nil {
			t.Fatalf("RunRepoMaintenance: %v", err)
		}
	}

	packs, _ := filepath.Glob(filepath.Join(bare, "objects", "pack", "*.pack"))
	bitmaps, _ := filepath.Glob(filepath.Join(bare, "objects", "pack", "multi-pack-index-*.bitmap"))
	if len(packs) < 2 || len(bitmaps) == 0 {
		t.Fatalf("expected several packs and a multi-pack bitmap, got %d packs and %d bitmaps", len(packs), len(bitmaps))
	}

	// Repositories from earlier versions have "multi" stored; serving overrides it.
	if err := gitpkg.SetLocalConfig(t.Context(), bare, "pack.allowPackReuse", "multi"); err != nil {
		t.Fatalf("store multi: %v", err)
	}
	clone := func(dst, uploadPack string) error {
		cmd := exec.CommandContext(t.Context(), "git", "clone", "-q", "--bare", "--no-local", "--upload-pack", uploadPack, bare, dst)
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("clone: %w: %s", err, out)
		}
		return nil
	}
	// Not an assertion: a fixed git is welcome to pass.
	t.Logf("clone with the stored multi setting: %v", clone(filepath.Join(root, "multi.git"), "git upload-pack"))

	dst := filepath.Join(root, "clone.git")
	if err := clone(dst, "git "+strings.Join(gitutil.ServeGitConfigArgs(), " ")+" upload-pack"); err != nil {
		t.Fatal(err)
	}
	runGitMaintenanceTestCmd(t, dst, "fsck", "--full")

	// Maintenance corrects the stored value, and keeps any other choice.
	for stored, want := range map[string]string{"multi": "false", "single": "single"} {
		if err := gitpkg.SetLocalConfig(t.Context(), bare, "pack.allowPackReuse", stored); err != nil {
			t.Fatalf("store %s: %v", stored, err)
		}
		if err := maintain(t, bare); err != nil {
			t.Fatalf("RunRepoMaintenance: %v", err)
		}
		cmd := exec.CommandContext(t.Context(), "git", "config", "--local", "--get", "pack.allowPackReuse")
		cmd.Dir = bare
		out, err := cmd.Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("stored %s: got %q after maintenance (err=%v), want %q", stored, got, err, want)
		}
	}
}

func TestGitMaintenance_OverlapGuard(t *testing.T) {
	dp := t.TempDir()
	dbPath := filepath.Join(dp, "combine.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	st, err := infra.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close() //nolint:errcheck

	cfg := config.DefaultConfig()
	cfg.DataPath = dp

	ctx := t.Context()
	ctx = config.WithContext(ctx, cfg)
	ctx = log.WithContext(ctx, log.Default())
	be := backend.New(ctx, st, backend.BackendConfig{
		Ports:        testports.New(dp),
		DataDir:      dp,
		GitRefFormat: domain.RefFormatReftable,
	}, log.Default())
	ctx = backend.WithContext(ctx, be)
	ctx = domain.WithStoreContext(ctx, st)

	job := &gitMaintenance{}

	// Simulate an active sweep: Func() should return immediately while running=true.
	job.running.Store(true)
	defer job.running.Store(false)
	job.Func(ctx)()
	if !job.running.Load() {
		t.Fatal("overlap guard unexpectedly cleared running flag")
	}
}

func maintain(t *testing.T, path string) error {
	t.Helper()
	r, err := gitpkg.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return r.Maintain(t.Context())
}
