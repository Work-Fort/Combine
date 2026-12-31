package git

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

type browseRepo struct {
	r          *Repository
	c1, c2, c3 string
}

func writeTestFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func numbered(n int, prefix string) string {
	var sb strings.Builder
	for i := 1; i <= n; i++ {
		sb.WriteString(prefix)
		sb.WriteString(strings.Repeat("x", i%3))
		sb.WriteString("\n")
	}
	return sb.String()
}

// seedBrowseRepo makes a bare repository: c1 (root, tagged v1 annotated),
// c2 on main and c3 on branch feat off c1.
func seedBrowseRepo(t *testing.T) *browseRepo {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "browse.git")
	work := filepath.Join(t.TempDir(), "work")
	runGitTestCmd(t, filepath.Dir(work), "init", "-b", "main", work)
	writeTestFile(t, work, "README.md", "hello\n")
	writeTestFile(t, work, "old.txt", numbered(20, "line"))
	writeTestFile(t, work, "bin.dat", "a\x00b")
	writeTestFile(t, work, "spaced name.txt", "one\n")
	writeTestFile(t, work, "gone.txt", "bye\n")
	runGitTestCmd(t, work, "add", "-A")
	runGitTestCmd(t, work, "commit", "-m", "initial commit\n\nwith body")
	runGitTestCmd(t, work, "tag", "-a", "v1", "-m", "v1")
	c1 := runGitTestCmd(t, work, "rev-parse", "HEAD")

	writeTestFile(t, work, "README.md", "hello\nworld")
	runGitTestCmd(t, work, "mv", "old.txt", "new.txt")
	writeTestFile(t, work, "new.txt", strings.Replace(numbered(20, "line"), "linex\n", "changed\n", 1))
	writeTestFile(t, work, "bin.dat", "c\x00d")
	writeTestFile(t, work, "spaced name.txt", "one\ntwo\n")
	writeTestFile(t, work, "dir/é.txt", "-- a/x\n--- b\n")
	runGitTestCmd(t, work, "rm", "-q", "gone.txt")
	runGitTestCmd(t, work, "add", "-A")
	runGitTestCmd(t, work, "commit", "-m", "second")
	c2 := runGitTestCmd(t, work, "rev-parse", "HEAD")

	runGitTestCmd(t, work, "checkout", "-q", "-b", "feat", c1)
	writeTestFile(t, work, "feat.txt", "feature\n")
	runGitTestCmd(t, work, "add", "feat.txt")
	runGitTestCmd(t, work, "commit", "-m", "feature")
	c3 := runGitTestCmd(t, work, "rev-parse", "HEAD")

	runGitTestCmd(t, filepath.Dir(bare), "clone", "-q", "--bare", work, bare)
	runGitTestCmd(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	r, err := Open(bare)
	if err != nil {
		t.Fatal(err)
	}
	return &browseRepo{r: r, c1: c1, c2: c2, c3: c3}
}

func fileByPath(d *domain.StructuredDiff, path string) *domain.DiffFile {
	for i := range d.Files {
		if d.Files[i].Path == path {
			return &d.Files[i]
		}
	}
	return nil
}

func TestStructuredDiff(t *testing.T) {
	b := seedBrowseRepo(t)
	ctx := t.Context()
	d, err := b.r.StructuredDiff(ctx, b.c1, b.c2, domain.DefaultDiffLimits(""))
	if err != nil {
		t.Fatal(err)
	}
	if d.Truncated || d.TotalFiles != 6 || len(d.Files) != 6 {
		t.Fatalf("diff = %+v", d)
	}

	readme := fileByPath(d, "README.md")
	if readme == nil || readme.Status != domain.DiffStatusModified || readme.Additions != 1 || readme.Deletions != 0 ||
		len(readme.OldSHA) != 40 || len(readme.NewSHA) != 40 || len(readme.Hunks) != 1 {
		t.Fatalf("README.md = %+v", readme)
	}
	want := []domain.DiffLine{
		{Type: domain.DiffLineContext, OldLine: 1, NewLine: 1, Content: "hello"},
		{Type: domain.DiffLineAdd, NewLine: 2, Content: "world"},
	}
	if h := readme.Hunks[0]; !slices.Equal(h.Lines, want) || h.Header != "@@ -1 +1,2 @@" || h.OldLines != 1 || h.NewLines != 2 {
		t.Errorf("README.md hunk = %+v", h)
	}

	renamed := fileByPath(d, "new.txt")
	if renamed == nil || renamed.Status != domain.DiffStatusRenamed || renamed.OldPath != "old.txt" ||
		renamed.Additions != 1 || renamed.Deletions != 1 {
		t.Fatalf("new.txt = %+v", renamed)
	}
	if bin := fileByPath(d, "bin.dat"); bin == nil || !bin.IsBinary || len(bin.Hunks) != 0 || bin.Status != domain.DiffStatusModified {
		t.Errorf("bin.dat = %+v", bin)
	}
	if sp := fileByPath(d, "spaced name.txt"); sp == nil || sp.Additions != 1 || sp.Hunks[0].NewStart != 1 {
		t.Errorf("spaced name.txt = %+v", sp)
	}
	uni := fileByPath(d, "dir/é.txt")
	if uni == nil || uni.Status != domain.DiffStatusAdded || uni.OldSHA != "" || uni.Additions != 2 ||
		uni.Hunks[0].Lines[1].Content != "--- b" {
		t.Errorf("dir/é.txt = %+v", uni)
	}
	if gone := fileByPath(d, "gone.txt"); gone == nil || gone.Status != domain.DiffStatusDeleted || gone.NewSHA != "" ||
		gone.Deletions != 1 || gone.Hunks[0].Lines[0] != (domain.DiffLine{Type: domain.DiffLineDel, OldLine: 1, Content: "bye"}) {
		t.Errorf("gone.txt = %+v", gone)
	}

	// Scoped to one file by its old path.
	one, err := b.r.StructuredDiff(ctx, b.c1, b.c2, domain.FullFileDiffLimits("old.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if one.TotalFiles != 1 || len(one.Files) != 1 || one.Files[0].Path != "new.txt" {
		t.Errorf("scoped diff = %+v", one)
	}

	// Caps truncate files explicitly.
	lim := domain.DefaultDiffLimits("")
	lim.MaxFileLines = 3
	lim.MaxFiles = 5
	capped, err := b.r.StructuredDiff(ctx, b.c1, b.c2, lim)
	if err != nil {
		t.Fatal(err)
	}
	if !capped.Truncated || capped.TotalFiles != 6 || len(capped.Files) != 5 {
		t.Fatalf("capped = %+v", capped)
	}
	if f := fileByPath(capped, "new.txt"); f == nil || !f.IsTruncated || len(f.Hunks) != 0 || f.Additions != 1 {
		t.Errorf("capped new.txt = %+v", f)
	}

	// The root commit against the empty tree adds everything.
	empty, err := b.r.EmptyTree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	root, err := b.r.StructuredDiff(ctx, empty, b.c1, domain.DefaultDiffLimits(""))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range root.Files {
		if f.Status != domain.DiffStatusAdded {
			t.Errorf("root file %s = %s", f.Path, f.Status)
		}
	}
	if root.TotalFiles != 5 {
		t.Errorf("root files = %d", root.TotalFiles)
	}
}

func TestResolveAndMergeBase(t *testing.T) {
	b := seedBrowseRepo(t)
	ctx := t.Context()
	for rev, want := range map[string]string{"main": b.c2, "feat": b.c3, "v1": b.c1, b.c1[:10]: b.c1, "refs/heads/main": b.c2} {
		if got, err := b.r.ResolveCommit(ctx, rev); err != nil || got != want {
			t.Errorf("ResolveCommit(%s) = %s, %v; want %s", rev, got, err, want)
		}
	}
	for _, rev := range []string{"nope", "-x", "", "main:README.md"} {
		if _, err := b.r.ResolveCommit(ctx, rev); !errors.Is(err, domain.ErrRevisionNotExist) {
			t.Errorf("ResolveCommit(%q) = %v", rev, err)
		}
	}
	if mb, err := b.r.MergeBaseOf(ctx, b.c2, b.c3); err != nil || mb != b.c1 {
		t.Errorf("MergeBaseOf = %s, %v", mb, err)
	}
	if !b.r.HasCommit(ctx, b.c3) || b.r.HasCommit(ctx, strings.Repeat("ab", 20)) {
		t.Error("HasCommit")
	}
}

func TestBlobLines(t *testing.T) {
	b := seedBrowseRepo(t)
	ctx := t.Context()
	got, err := b.r.BlobLines(ctx, b.c2, "new.txt", 2, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got.TotalLines != 20 || got.IsBinary || len(got.Lines) != 3 || got.Lines[0] != (domain.BlobLine{Line: 2, Content: "linexx"}) ||
		got.Lines[2].Line != 4 {
		t.Errorf("BlobLines = %+v", got)
	}
	// No trailing newline: the last line counts.
	got, err = b.r.BlobLines(ctx, b.c2, "README.md", 1, 10)
	if err != nil || got.TotalLines != 2 || len(got.Lines) != 2 || got.Lines[1].Content != "world" {
		t.Errorf("README.md = %+v, %v", got, err)
	}
	got, err = b.r.BlobLines(ctx, b.c2, "bin.dat", 1, 10)
	if err != nil || !got.IsBinary || len(got.Lines) != 0 {
		t.Errorf("bin.dat = %+v, %v", got, err)
	}
	if _, err := b.r.BlobLines(ctx, b.c2, "missing.txt", 1, 2); !errors.Is(err, domain.ErrFileNotFound) {
		t.Errorf("missing = %v", err)
	}
	if _, err := b.r.BlobLines(ctx, b.c2, "dir", 1, 2); !errors.Is(err, domain.ErrNotBlob) {
		t.Errorf("dir = %v", err)
	}
	got, err = b.r.BlobLines(ctx, b.c2, "spaced name.txt", 5, 9)
	if err != nil || got.TotalLines != 2 || len(got.Lines) != 0 {
		t.Errorf("past the end = %+v, %v", got, err)
	}
}

func TestRefsAndLog(t *testing.T) {
	b := seedBrowseRepo(t)
	ctx := t.Context()
	heads, err := b.r.ListRefs(ctx, "refs/heads/")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(heads, []domain.RefInfo{{Name: "feat", SHA: b.c3}, {Name: "main", SHA: b.c2}}) {
		t.Errorf("heads = %+v", heads)
	}
	tags, err := b.r.ListRefs(ctx, "refs/tags/")
	if err != nil || !slices.Equal(tags, []domain.RefInfo{{Name: "v1", SHA: b.c1}}) {
		t.Errorf("tags = %+v, %v", tags, err)
	}
	if b.r.DefaultBranch() != "main" {
		t.Errorf("default branch = %q", b.r.DefaultBranch())
	}

	log, err := b.r.CommitLog(ctx, []string{b.c2}, "", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 || log[0].SHA != b.c2 || !slices.Equal(log[0].Parents, []string{b.c1}) || log[0].Message != "second" ||
		log[1].Message != "initial commit\n\nwith body" || len(log[1].Parents) != 0 || log[0].Author != "Tester" ||
		log[0].AuthorEmail != "tester@example.com" || log[0].Date.IsZero() || !strings.HasPrefix(b.c2, log[0].ShortSHA) {
		t.Errorf("log = %+v", log)
	}
	page, err := b.r.CommitLog(ctx, []string{"main"}, "", 1, 1)
	if err != nil || len(page) != 1 || page[0].SHA != b.c1 {
		t.Errorf("page 2 = %+v, %v", page, err)
	}
	between, err := b.r.CommitLog(ctx, []string{b.c3, "^" + b.c2}, "", 0, 10)
	if err != nil || len(between) != 1 || between[0].SHA != b.c3 {
		t.Errorf("between = %+v, %v", between, err)
	}
	if n, err := b.r.CountRevs(ctx, []string{b.c3, "^" + b.c2}); err != nil || n != 1 {
		t.Errorf("CountRevs = %d, %v", n, err)
	}
	if _, err := b.r.CommitLog(ctx, []string{"nope"}, "", 0, 1); !errors.Is(err, domain.ErrRevisionNotExist) {
		t.Errorf("log of unknown rev = %v", err)
	}
}
