package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func runGitTestCmd(t *testing.T, dir string, args ...string) string {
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
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func seedBareRepoWithCommit(t *testing.T, barePath, refFormat string) {
	t.Helper()
	ctx := t.Context()
	if _, err := InitWithRefFormat(ctx, barePath, true, refFormat); err != nil {
		t.Fatalf("InitWithRefFormat(%s): %v", refFormat, err)
	}

	work := filepath.Join(t.TempDir(), "work")
	runGitTestCmd(t, filepath.Dir(work), "init", "-b", "main", work)
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runGitTestCmd(t, work, "add", "README.md")
	runGitTestCmd(t, work, "commit", "-m", "initial commit")
	runGitTestCmd(t, work, "remote", "add", "origin", barePath)
	runGitTestCmd(t, work, "push", "origin", "main")
	runGitTestCmd(t, barePath, "symbolic-ref", "HEAD", "refs/heads/main")
}

func TestInitWithRefFormat_ReftableAndFiles(t *testing.T) {
	for _, rf := range []string{domain.RefFormatReftable, domain.RefFormatFiles} {
		t.Run(rf, func(t *testing.T) {
			bare := filepath.Join(t.TempDir(), "repo.git")
			repo, err := InitWithRefFormat(t.Context(), bare, true, rf)
			if err != nil {
				t.Fatalf("InitWithRefFormat: %v", err)
			}
			got, err := repo.RefFormat(t.Context())
			if err != nil {
				t.Fatalf("RefFormat: %v", err)
			}
			if got != rf {
				t.Fatalf("got ref format %q, want %q", got, rf)
			}
		})
	}
}

func TestMigrateRefs_And_ThroughputConfig(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "legacy.git")
	seedBareRepoWithCommit(t, bare, domain.RefFormatFiles)

	r, err := Open(bare)
	if err != nil {
		t.Fatalf("Open before migrate: %v", err)
	}
	beforeHash, err := r.ShowRefVerify("refs/heads/main")
	if err != nil {
		t.Fatalf("ShowRefVerify before migrate: %v", err)
	}

	changed, err := MigrateRefs(t.Context(), bare, domain.RefFormatReftable)
	if err != nil {
		t.Fatalf("MigrateRefs to reftable: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true on files -> reftable migration")
	}

	changedAgain, err := MigrateRefs(t.Context(), bare, domain.RefFormatReftable)
	if err != nil {
		t.Fatalf("second MigrateRefs: %v", err)
	}
	if changedAgain {
		t.Fatal("expected changed=false when already reftable")
	}

	r, err = Open(bare)
	if err != nil {
		t.Fatalf("Open reftable repo: %v", err)
	}
	gotFmt, err := r.RefFormat(t.Context())
	if err != nil {
		t.Fatalf("RefFormat after migrate: %v", err)
	}
	if gotFmt != domain.RefFormatReftable {
		t.Fatalf("got format %q, want %q", gotFmt, domain.RefFormatReftable)
	}
	afterHash, err := r.ShowRefVerify("refs/heads/main")
	if err != nil {
		t.Fatalf("ShowRefVerify after migrate: %v", err)
	}
	if afterHash != beforeHash {
		t.Fatalf("ref hash changed across migration: %s != %s", afterHash, beforeHash)
	}

	// Verify SetLocalConfig and ApplyThroughputConfig preserve reftable extensions.
	if err := SetLocalConfig(t.Context(), bare, "lfs.url", "https://example.invalid/repo.git/info/lfs"); err != nil {
		t.Fatalf("SetLocalConfig lfs.url: %v", err)
	}
	if err := ApplyThroughputConfig(t.Context(), bare); err != nil {
		t.Fatalf("ApplyThroughputConfig: %v", err)
	}

	rawCfg, err := os.ReadFile(filepath.Join(bare, "config"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	cfgText := string(rawCfg)
	for _, want := range []string{
		"refstorage = reftable",
		"autogc = false",
		"allowpackreuse = false",
		"multiPackIndex = true",
		"commitGraph = true",
	} {
		if !strings.Contains(strings.ToLower(cfgText), strings.ToLower(want)) {
			t.Fatalf("expected config to contain %q, got:\n%s", want, cfgText)
		}
	}
}
