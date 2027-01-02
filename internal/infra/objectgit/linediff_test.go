package objectgit

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// randomLines makes lines of which many are equal, some are blank and some indented.
func randomLines(r *rand.Rand, n, kinds int) string {
	var b strings.Builder
	for range n {
		k := r.IntN(kinds)
		fmt.Fprintf(&b, "%s%s\n", strings.Repeat("\t", k%3), []string{"", "}", "if x {", "a", "b", "c"}[k%6])
	}
	return b.String()
}

// applyEdits makes b of a.
func applyEdits(a, b [][]byte, edits []lineEdit) (out []byte, cost int) {
	at := 0
	for _, e := range edits {
		out = append(out, bytes.Join(a[at:e.a0], nil)...)
		out = append(out, bytes.Join(b[e.b0:e.b1], nil)...)
		at = e.a1
		cost += e.a1 - e.a0 + e.b1 - e.b0
	}
	return append(out, bytes.Join(a[at:], nil)...), cost
}

// fewest returns how few lines can be removed and added to make b of a.
func fewest(a, b [][]byte) int {
	last := make([]int, len(b)+1)
	for j := range last {
		last[j] = j
	}
	for i := range a {
		row := make([]int, len(b)+1)
		row[0] = i + 1
		for j := range b {
			if row[j+1] = min(row[j], last[j+1]) + 1; bytes.Equal(a[i], b[j]) {
				row[j+1] = min(row[j+1], last[j])
			}
		}
		last = row
	}
	return last[len(b)]
}

func TestDiffLinesIsRightAndShort(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 3000 {
		kinds := 1 + r.IntN(18)
		a, b := splitLines([]byte(randomLines(r, r.IntN(30), kinds))), splitLines([]byte(randomLines(r, r.IntN(30), kinds)))
		for _, indent := range []bool{false, true} {
			edits := diffLines(a, b, indent)
			got, cost := applyEdits(a, b, edits)
			if !bytes.Equal(got, bytes.Join(b, nil)) {
				t.Fatalf("%q to %q: %v makes %q", a, b, edits, got)
			}
			if want := fewest(a, b); cost != want {
				t.Fatalf("%q to %q: %v has %d lines, not %d", a, b, edits, cost, want)
			}
			for i := 1; i < len(edits); i++ {
				if edits[i].a0 <= edits[i-1].a1 || edits[i].b0 <= edits[i-1].b1 {
					t.Fatalf("%v touch", edits)
				}
			}
		}
	}
}

// A search that is given up must still be right, and end soon.
func TestDiffLinesWithTooManyDifferences(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	lines := func() (out [][]byte) {
		for range 20000 {
			out = append(out, fmt.Appendf(nil, "%d\n", r.IntN(50)))
		}
		return out
	}
	a, b := lines(), lines()
	if got, _ := applyEdits(a, b, diffLines(a, b, true)); !bytes.Equal(got, bytes.Join(b, nil)) {
		t.Error("the edits don't make the new file")
	}
}

// Edits of real changes are where Git puts them.
func TestDiffLinesLikeGit(t *testing.T) {
	dir := t.TempDir()
	r := rand.New(rand.NewPCG(7, 8))
	same, all := 0, 0
	var oldNames []string
	for i := range 60 {
		lines := strings.SplitAfter(randomLines(r, 60, 18), "\n")
		for j := range lines {
			if r.IntN(3) == 0 && lines[j] != "" {
				lines[j] = fmt.Sprintf("\tcall%d()\n", j)
			}
		}
		before := strings.Join(lines, "")
		for range 1 + r.IntN(4) {
			at := r.IntN(len(lines) - 6)
			switch n := 1 + r.IntN(5); r.IntN(3) {
			case 0:
				lines = append(lines[:at:at], lines[at+n:]...)
			case 1: // the same again, as with a copied function
				lines = append(lines[:at+n:at+n], lines[at:]...)
			case 2:
				lines[at] = fmt.Sprintf("new %d\n", r.IntN(99))
			}
		}
		name := filepath.Join(dir, fmt.Sprint(i))
		if err := os.WriteFile(name+".a", []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name+".b", []byte(strings.Join(lines, "")), 0o600); err != nil {
			t.Fatal(err)
		}
		oldNames = append(oldNames, name)
	}
	for _, name := range oldNames {
		a, err := os.ReadFile(name + ".a")
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(name + ".b")
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(a, b) {
			continue
		}
		var got bytes.Buffer
		writeHunks(&got, splitLines(a), splitLines(b))
		_, want, _ := strings.Cut(gitDiffNoIndex(t, dir, name+".a", name+".b"), "\n@@")
		all++
		if got.String() == "@@"+want {
			same++
		} else {
			t.Logf("got\n%swant\n@@%s", got.String(), want)
		}
	}
	// A few have several shortest edits, and Git may find another one.
	if same < all*9/10 {
		t.Errorf("only %d of %d diffs are those of Git", same, all)
	}
}
