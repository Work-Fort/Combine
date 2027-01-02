package git

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// historyRepo has a branch feature with two commits since main left it, and a later
// commit on main.
func historyRepo(t *testing.T) (repos *Repositories, r *Repository) {
	t.Helper()
	r, _ = seededRepo(t, domain.RefFormatReftable)
	work := filepath.Join(t.TempDir(), "w")
	runGitTestCmd(t, t.TempDir(), "clone", r.Path, work)
	commit := func(file, text, message string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		runGitTestCmd(t, work, "add", "-A")
		runGitTestCmd(t, work, "commit", "--author=Ada L <ada@example.com>", "--date=1700000000 +0200", "-m", message)
	}
	runGitTestCmd(t, work, "checkout", "-b", "feature")
	commit("one.txt", "one\n", "feat: one\n\nFirst paragraph.\n\nparent of all\nauthor nobody")
	commit("README.md", "hello there\n", "fix: two")
	runGitTestCmd(t, work, "checkout", "main")
	commit("main.txt", "main\n", "main only")
	runGitTestCmd(t, work, "push", "origin", "main", "feature")
	return NewRepositories(filepath.Dir(r.Path)), r
}

func TestCommitReads(t *testing.T) {
	repos, r := historyRepo(t)
	one, two := runGitTestCmd(t, r.Path, "rev-parse", "feature~1"), runGitTestCmd(t, r.Path, "rev-parse", "feature")
	const body = "feat: one\n\nFirst paragraph.\n\nparent of all\nauthor nobody\n"

	between, err := r.CommitsBetween("main", "feature")
	if err != nil || len(between) != 2 {
		t.Fatalf("between: %+v, %v", between, err)
	}
	if c := between[0]; c.SHA != two || c.ShortSHA != two[:7] || c.Message != "fix: two\n" || !slices.Equal(c.Parents, []string{one}) {
		t.Errorf("newest: %+v", c)
	}
	if c := between[1]; c.SHA != one || c.Message != body || c.Author != "Ada L" || c.AuthorEmail != "ada@example.com" || !c.Date.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("oldest: %+v", c)
	}
	if none, err := r.CommitsBetween("feature", "feature"); err != nil || none == nil || len(none) != 0 {
		t.Errorf("same branch: %#v, %v", none, err)
	}

	last, err := repos.LastCommits("r", two, 2)
	if err != nil || len(last) != 2 {
		t.Fatalf("last: %+v, %v", last, err)
	}
	if c := last[1]; c.ID != one || c.Title != "feat: one" || c.Message != body || c.Author.Name != "Ada L" || c.Committer.Email != "tester@example.com" || c.Committer.When.IsZero() {
		t.Errorf("last: %+v", c)
	}
	if all, err := repos.LastCommits("r", two, 0); err != nil || len(all) != 3 {
		t.Errorf("no limit: %d, %v", len(all), err)
	}
	if some, err := repos.LastCommits("r", one+".."+two, 20); err != nil || len(some) != 1 {
		t.Errorf("range: %d, %v", len(some), err)
	}
}

func TestPatchBetweenStartsAtMergeBase(t *testing.T) {
	_, r := historyRepo(t)
	patch, err := r.PatchBetween("main", "feature")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"diff --git a/README.md b/README.md\n", "-hello\n+hello there\n", "new file mode 100644\n", "--- /dev/null\n+++ b/one.txt\n@@ -0,0 +1 @@\n+one\n"} {
		if !strings.Contains(patch, want) {
			t.Errorf("no %q in:\n%s", want, patch)
		}
	}
	if strings.Contains(patch, "main.txt") {
		t.Errorf("the patch has changes of the base:\n%s", patch)
	}
	if same, err := r.PatchBetween("feature", "feature"); err != nil || same != "" {
		t.Errorf("same branch: %q, %v", same, err)
	}
}

// The repository's own settings neither run a program nor change the format.
func TestPatchBetweenIgnoresRepositoryDiffSettings(t *testing.T) {
	_, r := historyRepo(t)
	want, err := r.PatchBetween("main", "feature")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	tool := filepath.Join(t.TempDir(), "tool")
	writeScript(t, tool, "echo ran >>'"+marker+"'\ncat \"$1\"")
	for key, v := range map[string]string{"diff.external": tool, "diff.x.textconv": tool, "diff.noprefix": "true", "color.ui": "always"} {
		runGitTestCmd(t, r.Path, "config", key, v)
	}
	if err := os.MkdirAll(filepath.Join(r.Path, "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.Path, "info", "attributes"), []byte("* diff=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := r.PatchBetween("main", "feature"); err != nil || got != want {
		t.Errorf("%v, got:\n%s\nwant:\n%s", err, got, want)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("Git ran a program of the repository")
	}
}

// Git quotes only one of the two names here, which the parser can't read.
func TestPatchBetweenUnreadableNames(t *testing.T) {
	r, _ := seededRepo(t, domain.RefFormatFiles)
	work := filepath.Join(t.TempDir(), "w")
	runGitTestCmd(t, t.TempDir(), "clone", r.Path, work)
	runGitTestCmd(t, work, "mv", "README.md", "é.md")
	runGitTestCmd(t, work, "commit", "-m", "to")
	runGitTestCmd(t, work, "push", "origin", "HEAD:refs/heads/to")
	runGitTestCmd(t, work, "mv", "é.md", "plain.md")
	runGitTestCmd(t, work, "commit", "-m", "from")
	runGitTestCmd(t, work, "push", "origin", "HEAD:refs/heads/from")
	if patch, err := r.PatchBetween("to", "from"); err == nil || !strings.Contains(err.Error(), "parse diff") {
		t.Errorf("%q, %v", patch, err)
	}
}

func TestHistoryReadErrors(t *testing.T) {
	repos, r := historyRepo(t)
	if _, err := repos.Create(t.Context(), "empty", domain.RefFormatReftable); err != nil {
		t.Fatal(err)
	}
	empty, err := Open(repos.Path("empty"))
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"patch, empty":        func() error { _, err := empty.PatchBetween("main", "feature"); return err },
		"patch, no base":      func() error { _, err := r.PatchBetween("gone", "feature"); return err },
		"patch, no head":      func() error { _, err := r.PatchBetween("main", "gone"); return err },
		"commits, empty":      func() error { _, err := empty.CommitsBetween("main", "feature"); return err },
		"commits, no base":    func() error { _, err := r.CommitsBetween("gone", "feature"); return err },
		"commits, no head":    func() error { _, err := r.CommitsBetween("main", "gone"); return err },
		"last, empty":         func() error { _, err := repos.LastCommits("empty", "HEAD", 5); return err },
		"last, no ref":        func() error { _, err := repos.LastCommits("r", "gone", 5); return err },
		"last, zero":          func() error { _, err := repos.LastCommits("r", "main.."+domain.ZeroOID, 5); return err },
		"last, option":        func() error { _, err := repos.LastCommits("r", "--all", 5); return err },
		"last, no repository": func() error { _, err := repos.LastCommits("gone", "main", 5); return err },
	} {
		if err := run(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := repos.Open("gone"); !os.IsNotExist(err) {
		t.Errorf("open: %v, want not exist", err)
	}
}

func TestParseCommit(t *testing.T) {
	c, err := parseCommit("id", "tree t\nparent a\nparent b\nauthor  <e@x> 5 +0000\ncommitter C <c@x> 6 -0100\ngpgsig -----BEGIN\n \n author x\n -----END\n\nsubject\n\nbody\n")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.parents, []string{"a", "b"}) || c.author.Name != "" || c.author.Email != "e@x" ||
		c.committer.Name != "C" || c.committer.When.Unix() != 6 || c.message != "subject\n\nbody\n" {
		t.Errorf("%+v", c)
	}
	for _, bad := range []string{"author nobody\n\nm", "author a <e> soon\n\nm"} {
		if _, err := parseCommit("id", bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	for _, bad := range []string{"id missing\n", "id blob 1\nx\n", "id commit 9\nx\n", "id commit -2\n\n", "id"} {
		if _, err := parseCommits([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}
