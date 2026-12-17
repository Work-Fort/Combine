package domain

import (
	"errors"
	"strings"
	"testing"
)

const sampleGitDiff = `diff --git "a/caf\303\251 \"q\".txt" "b/caf\303\251 \"q\".txt"
index 1111111111111111111111111111111111111111..2222222222222222222222222222222222222222 100644
--- "a/caf\303\251 \"q\".txt"
+++ "b/caf\303\251 \"q\".txt"
@@ -1,2 +1,2 @@ ctx
--- a/not a header
+++ b/not a header
diff --git a/with space.txt b/with space.txt
old mode 100644
new mode 100755
diff --git a/a.txt b/b.txt
similarity index 90%
rename from a.txt
rename to b.txt
index 3333333333333333333333333333333333333333..4444444444444444444444444444444444444444
--- a/a.txt
+++ b/b.txt
@@ -1 +1 @@
-x
+y
\ No newline at end of file
diff --git a/img.png b/img.png
new file mode 100644
index 0000000000000000000000000000000000000000..5555555555555555555555555555555555555555
Binary files /dev/null and b/img.png differ
diff --git a/empty b/empty
deleted file mode 100644
index 6666666666666666666666666666666666666666..0000000000000000000000000000000000000000
`

func parseSample(t *testing.T, lim DiffLimits) *StructuredDiff {
	t.Helper()
	b := NewDiffBuilder(lim)
	if err := b.ParseGit(strings.NewReader(sampleGitDiff)); err != nil {
		t.Fatal(err)
	}
	return b.Result()
}

func TestParseGitDiff(t *testing.T) {
	d := parseSample(t, DefaultDiffLimits(""))
	if d.TotalFiles != 5 || len(d.Files) != 5 || d.Truncated {
		t.Fatalf("diff = %+v", d)
	}
	q := d.Files[0]
	if q.Path != `café "q".txt` || q.Additions != 1 || q.Deletions != 1 || q.OldSHA != strings.Repeat("1", 40) ||
		len(q.Hunks) != 1 || q.Hunks[0].Lines[0].Content != "-- a/not a header" || q.Hunks[0].Lines[1].Content != "++ b/not a header" {
		t.Errorf("quoted = %+v", q)
	}
	if m := d.Files[1]; m.Path != "with space.txt" || m.Status != DiffStatusModified || len(m.Hunks) != 0 {
		t.Errorf("mode change = %+v", m)
	}
	r := d.Files[2]
	if r.Path != "b.txt" || r.OldPath != "a.txt" || r.Status != DiffStatusRenamed || r.Additions != 1 || r.Deletions != 1 ||
		len(r.Hunks[0].Lines) != 2 || r.Hunks[0].Lines[1] != (DiffLine{Type: DiffLineAdd, NewLine: 1, Content: "y"}) {
		t.Errorf("rename = %+v", r)
	}
	if b := d.Files[3]; b.Path != "img.png" || !b.IsBinary || b.Status != DiffStatusAdded || b.OldSHA != "" || b.NewSHA == "" {
		t.Errorf("binary = %+v", b)
	}
	if e := d.Files[4]; e.Path != "empty" || e.Status != DiffStatusDeleted || e.NewSHA != "" {
		t.Errorf("deleted empty = %+v", e)
	}

	one := parseSample(t, FullFileDiffLimits("a.txt"))
	if one.TotalFiles != 1 || len(one.Files) != 1 || one.Files[0].Path != "b.txt" || len(one.Files[0].Hunks) != 1 {
		t.Errorf("scoped = %+v", one)
	}
}

func TestDiffTruncation(t *testing.T) {
	lim := DefaultDiffLimits("")
	lim.MaxTotalLines = 3
	d := parseSample(t, lim)
	// The first file's 2 lines fit, the rename's 2 would not: it is
	// truncated but counted.
	if !d.Truncated || d.Files[0].IsTruncated || !d.Files[2].IsTruncated || len(d.Files[2].Hunks) != 0 || d.Files[2].Additions != 1 {
		t.Errorf("truncated = %+v", d)
	}

	// A single huge line is clipped while reading and truncates its file.
	huge := "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -0,0 +1 @@\n+" + strings.Repeat("z", 1<<20) + "\n"
	lim = DefaultDiffLimits("")
	lim.MaxFileBytes, lim.MaxTotalBytes = 1000, 1000
	b := NewDiffBuilder(lim)
	if err := b.ParseGit(strings.NewReader(huge)); err != nil {
		t.Fatal(err)
	}
	if got := b.Result(); !got.Truncated || !got.Files[0].IsTruncated || got.Files[0].Additions != 1 {
		t.Errorf("huge = %+v", got.Files)
	}
}

func TestParsePatch(t *testing.T) {
	d, err := BuildForgePRDiff([]ForgePRFile{
		{Path: "a", Status: DiffStatusModified, Patch: "@@ -1,2 +1,2 @@\n a\n-b\n+c"},
		{Path: "big", Status: DiffStatusModified, Additions: 10},
	}, true, DefaultDiffLimits(""))
	if err != nil {
		t.Fatal(err)
	}
	if !d.Truncated || d.Files[0].Additions != 1 || d.Files[0].Deletions != 1 || !d.Files[1].IsTruncated || d.Files[1].Additions != 10 {
		t.Errorf("diff = %+v", d)
	}
	if _, err := BuildForgePRDiff([]ForgePRFile{{Path: "a", Patch: "garbage"}}, false, DefaultDiffLimits("")); !errors.Is(err, ErrInvalidDiff) {
		t.Errorf("garbage patch = %v", err)
	}
	if _, err := BuildForgePRDiff([]ForgePRFile{{Path: "a", Patch: "@@ -x +1 @@"}}, false, DefaultDiffLimits("")); !errors.Is(err, ErrInvalidDiff) {
		t.Errorf("bad header = %v", err)
	}
}
