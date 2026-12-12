package jobs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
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
	if _, err := gitpkg.InitWithRefFormat(t.Context(), emptyBare, true, gitpkg.RefFormatReftable); err != nil {
		t.Fatalf("init empty bare repo: %v", err)
	}
	if err := RunRepoMaintenance(t.Context(), emptyBare); err != nil {
		t.Fatalf("RunRepoMaintenance on empty repo: %v", err)
	}

	popBare := filepath.Join(t.TempDir(), "populated.git")
	if _, err := gitpkg.InitWithRefFormat(t.Context(), popBare, true, gitpkg.RefFormatReftable); err != nil {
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

	if err := RunRepoMaintenance(t.Context(), popBare); err != nil {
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
		RepoDir:      filepath.Join(dp, "repos"),
		DataDir:      dp,
		GitRefFormat: gitpkg.RefFormatReftable,
	}, log.Default())
	ctx = backend.WithContext(ctx, be)
	ctx = domain.WithStoreContext(ctx, st)

	job := &gitMaintenance{}
	if got := job.Spec(ctx); got != "@every 1h" {
		t.Fatalf("Spec=%q, want @every 1h", got)
	}

	// Simulate an active sweep: Func() should return immediately while running=true.
	job.running.Store(true)
	defer job.running.Store(false)
	job.Func(ctx)()
	if !job.running.Load() {
		t.Fatal("overlap guard unexpectedly cleared running flag")
	}
}
