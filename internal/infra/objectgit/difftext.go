package objectgit

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// fileDiff is a file in a diff. Its lists of lines are charged until done.
type fileDiff struct {
	oldPath, newPath string
	old, new         treeEntry
	// score is the similarity of a file with a new name, and otherwise 0.
	score int
}

// diffFiles returns what changed between two trees, with files that got a new name as one
// change, in the order that Git shows.
func (o *objects) diffFiles(from, to OID) ([]fileDiff, error) {
	changes, err := o.diffTrees(from, to)
	if err != nil {
		return nil, err
	}
	renamed, err := o.findRenames(changes, true, nil)
	if err != nil {
		return nil, err
	}
	became, was := map[int]bool{}, map[int]rename{}
	for _, r := range renamed {
		became[r.from], was[r.to] = true, r
	}
	files := make([]fileDiff, 0, len(changes))
	for i, c := range changes {
		switch r, ok := was[i]; {
		case became[i]:
		case ok:
			files = append(files, fileDiff{changes[r.from].path, c.path, changes[r.from].old, c.new, r.score})
		case c.old.exists() && c.new.exists() && c.old.kind() != c.new.kind():
			// A file that became a link, or the like, is two changes.
			files = append(files, fileDiff{c.path, c.path, c.old, treeEntry{}, 0}, fileDiff{c.path, c.path, treeEntry{}, c.new, 0})
		default:
			files = append(files, fileDiff{c.path, c.path, c.old, c.new, 0})
		}
	}
	return files, nil
}

// fileContent is one side of a file in a diff.
type fileContent struct {
	lines  [][]byte
	binary bool
}

// content reads one side of a file. A submodule is a line with its commit.
func (o *objects) content(e treeEntry) (c fileContent, free func(), err error) {
	free = func() {}
	switch {
	case !e.exists():
		return c, free, nil
	case e.mode == domain.GitModeSubmodule:
		c.lines = [][]byte{fmt.Appendf(nil, "Subproject commit %s\n", e.id)}
		return c, free, nil
	}
	size, err := o.blobSize(e.id)
	if err != nil {
		return c, free, err
	}
	if size >= largeFile {
		c.binary = true
		return c, free, nil
	}
	data, err := o.read(e.id, Blob)
	if err != nil {
		return c, free, err
	}
	if isBinary(data) {
		o.done(data)
		c.binary = true
		return c, free, nil
	}
	charge := int64(bytes.Count(data, []byte("\n"))+1) * lineMemory
	if err := o.mem.grow(charge); err != nil {
		o.done(data)
		return c, free, err
	}
	c.lines = splitLines(data)
	return c, func() { o.mem.shrink(charge); o.done(data) }, nil
}

// pair reads both sides of a file, unless they are the same.
func (o *objects) pair(f *fileDiff) (a, b fileContent, free func(), err error) {
	if f.old.id == f.new.id {
		return a, b, func() {}, nil
	}
	a, freeA, err := o.content(f.old)
	if err != nil {
		return a, b, nil, err
	}
	b, freeB, err := o.content(f.new)
	if err != nil {
		freeA()
		return a, b, nil, err
	}
	return a, b, func() { freeA(); freeB() }, nil
}

// quotePath returns a path as Git writes it if it has special characters, and otherwise as
// it is.
func quotePath(s string) string {
	special := func(c byte) bool { return c < 0x20 || c == 0x7f || c == '"' || c == '\\' }
	plain := true
	for i := range len(s) {
		plain = plain && !special(s[i])
	}
	if plain {
		return s
	}
	const named = "\a\b\t\n\v\f\r\"\\"
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(s) {
		switch at := strings.IndexByte(named, s[i]); {
		case !special(s[i]):
			b.WriteByte(s[i])
		case at >= 0:
			b.WriteByte('\\')
			b.WriteByte(`abtnvfr"\`[at])
		default:
			fmt.Fprintf(&b, "\\%03o", s[i])
		}
	}
	b.WriteByte('"')
	return b.String()
}

// writeFile writes the change of a file like git diff --full-index. Without body, it only
// writes what the file is.
func (o *objects) writeFile(w *bytes.Buffer, f *fileDiff, body bool) error {
	oldName, newName := quotePath("a/"+f.oldPath), quotePath("b/"+f.newPath)
	fmt.Fprintf(w, "diff --git %s %s\n", oldName, newName)
	switch {
	case !f.old.exists():
		fmt.Fprintf(w, "new file mode %o\n", uint32(f.new.mode))
		oldName = "/dev/null"
	case !f.new.exists():
		fmt.Fprintf(w, "deleted file mode %o\n", uint32(f.old.mode))
		newName = "/dev/null"
	case f.old.mode != f.new.mode:
		fmt.Fprintf(w, "old mode %o\nnew mode %o\n", uint32(f.old.mode), uint32(f.new.mode))
	}
	if f.score > 0 {
		fmt.Fprintf(w, "similarity index %d%%\nrename from %s\nrename to %s\n", f.score*100/fullScore, quotePath(f.oldPath), quotePath(f.newPath))
	}
	if f.old.id == f.new.id {
		return nil
	}
	fmt.Fprintf(w, "index %s..%s", f.old.id, f.new.id)
	if f.old.mode == f.new.mode {
		fmt.Fprintf(w, " %o", uint32(f.old.mode))
	}
	w.WriteByte('\n')
	if !body {
		return nil
	}
	a, b, free, err := o.pair(f)
	if err != nil {
		return err
	}
	defer free()
	if a.binary || b.binary {
		fmt.Fprintf(w, "Binary files %s and %s differ\n", oldName, newName)
		return nil
	}
	for _, name := range []*string{&oldName, &newName} {
		if strings.Contains(*name, " ") {
			*name += "\t"
		}
	}
	if len(a.lines) > 0 || len(b.lines) > 0 {
		fmt.Fprintf(w, "--- %s\n+++ %s\n", oldName, newName)
	}
	writeHunks(w, a.lines, b.lines)
	return nil
}

// hunkContext is how many lines are shown around a change.
const hunkContext = 3

// writeHunks writes the changes between two files.
func writeHunks(w *bytes.Buffer, a, b [][]byte) {
	edits := diffLines(a, b, true)
	line := func(sign byte, l []byte) {
		w.WriteByte(sign)
		w.Write(l)
		if !bytes.HasSuffix(l, []byte("\n")) {
			w.WriteString("\n\\ No newline at end of file\n")
		}
	}
	title, searched := "", 0
	for len(edits) > 0 {
		n := 1
		for n < len(edits) && edits[n].a0-edits[n-1].a1 <= 2*hunkContext {
			n++
		}
		first, last := edits[0], edits[n-1]
		a0, b0 := max(0, first.a0-hunkContext), max(0, first.b0-hunkContext)
		a1, b1 := min(len(a), last.a1+hunkContext), min(len(b), last.b1+hunkContext)
		// The last line before the hunk that looks like the start of something.
		for i := a0 - 1; i >= searched; i-- {
			if t, ok := sectionTitle(a[i]); ok {
				title = " " + t
				break
			}
		}
		searched = max(searched, a0)
		fmt.Fprintf(w, "@@ -%s +%s @@%s\n", hunkRange(a0, a1), hunkRange(b0, b1), title)
		at := a0
		for _, e := range edits[:n] {
			for ; at < e.a0; at++ {
				line(' ', a[at])
			}
			for _, l := range a[e.a0:e.a1] {
				line('-', l)
			}
			for _, l := range b[e.b0:e.b1] {
				line('+', l)
			}
			at = e.a1
		}
		for ; at < a1; at++ {
			line(' ', a[at])
		}
		edits = edits[n:]
	}
}

func hunkRange(from, to int) string {
	switch to - from {
	case 0:
		return fmt.Sprintf("%d,0", from)
	case 1:
		return fmt.Sprint(from + 1)
	}
	return fmt.Sprintf("%d,%d", from+1, to-from)
}

// sectionTitle returns the start of a line that isn't indented, such as the one of a
// function.
func sectionTitle(l []byte) (string, bool) {
	const longest = 80
	if len(l) == 0 {
		return "", false
	}
	if c := l[0]; c != '_' && c != '$' && (c|0x20 < 'a' || c|0x20 > 'z') {
		return "", false
	}
	return string(bytes.TrimRight(l[:min(len(l), longest)], " \t\n\r")), true
}

// StructuredDiff implements domain.GitRepository.
func (r *Repository) StructuredDiff(ctx context.Context, from, to string, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	o, ids, err := r.at(ctx, from, to)
	if err != nil {
		return nil, err
	}
	defer o.close()
	for i := range ids {
		if ids[i], err = o.topTree(ids[i]); err != nil {
			return nil, err
		}
	}
	files, err := o.diffFiles(ids[0], ids[1])
	if err != nil {
		return nil, err
	}
	out := domain.NewDiffBuilder(lim)
	listed := 0
	var text bytes.Buffer
	for i := range files {
		f := &files[i]
		if lim.Path != "" && f.newPath != lim.Path && f.oldPath != lim.Path {
			continue
		}
		text.Reset()
		// Files over the limit are only counted.
		err := o.writeFile(&text, f, listed < lim.MaxFiles)
		if err == nil {
			listed++
			err = out.ParseGit(&text)
		}
		if err != nil {
			return nil, fmt.Errorf("diff of %s: %w", f.newPath, err)
		}
	}
	return out.Result(), nil
}

// The limits of a patch as text, which are those of the local adapter. Lines that are too
// long end the file.
const (
	patchFiles     = 1000
	patchFileLines = 1000
	patchLineBytes = 1000
)

// PatchBetween implements domain.GitRepository. The text is the one of the local adapter,
// which isn't quite the one of Git.
func (r *Repository) PatchBetween(base, head string) (string, error) {
	ctx, cancel := background()
	defer cancel()
	o, mergeBase, tip, err := r.sinceMergeBase(ctx, base, head)
	if err != nil {
		return "", err
	}
	defer o.close()
	files, err := o.diffFiles(mergeBase.tree, tip.tree)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	var text bytes.Buffer
	for i := range files[:min(len(files), patchFiles)] {
		if err := o.writePatch(&out, &text, &files[i]); err != nil {
			return "", fmt.Errorf("diff of %s: %w", files[i].newPath, err)
		}
		if err := o.mem.grow(int64(text.Len())); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}

// writePatch writes one file of a patch. text is used again for every file.
func (o *objects) writePatch(w *strings.Builder, text *bytes.Buffer, f *fileDiff) error {
	text.Reset()
	a, b, free, err := o.pair(f)
	if err != nil {
		return err
	}
	defer free()
	from, to := "a/"+f.oldPath, "b/"+f.newPath
	fmt.Fprintf(w, "diff --git %s %s\n", from, to)
	unchanged := f.old.id == f.new.id || f.score*100/fullScore == 100
	switch {
	case !f.old.exists():
		fmt.Fprintf(w, "new file mode %o\nindex %s..%s\n", uint32(f.new.mode), domain.ZeroOID, f.new.id)
		from = "/dev/null"
	case !f.new.exists():
		fmt.Fprintf(w, "deleted file mode %o\nindex %s..%s\n", uint32(f.old.mode), f.old.id, domain.ZeroOID)
		to = "/dev/null"
	default:
		if f.old.mode != f.new.mode {
			fmt.Fprintf(w, "old mode %o\nnew mode %o\n", uint32(f.old.mode), uint32(f.new.mode))
		}
		if f.oldPath != f.newPath {
			fmt.Fprintf(w, "rename from %s\nrename to %s\n", f.oldPath, f.newPath)
		}
		if !unchanged {
			fmt.Fprintf(w, "index %s..%s", f.old.id, f.new.id)
			if f.old.mode == f.new.mode {
				fmt.Fprintf(w, " %o", uint32(f.old.mode))
			}
			w.WriteByte('\n')
		}
	}
	switch {
	case a.binary || b.binary:
		if !unchanged {
			fmt.Fprintf(w, "Binary files %s and %s differ\n", from, to)
		}
		return nil
	case !unchanged:
		fmt.Fprintf(w, "--- %s\n+++ %s\n", from, to)
	}
	writeHunks(text, a.lines, b.lines)
	written := 0 // lines of the hunks that are complete
	inHunk := 0
	for line := range bytes.Lines(text.Bytes()) {
		if line[0] == '@' {
			written, inHunk = written+inHunk, 0
			if written > patchFileLines {
				break
			}
		}
		if line[0] == '\\' {
			continue
		}
		if line[0] != '@' && len(line)-1 > patchLineBytes {
			break
		}
		inHunk++
		w.Write(line)
	}
	return nil
}
