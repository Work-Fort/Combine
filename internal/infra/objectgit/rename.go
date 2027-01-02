package objectgit

import (
	"bytes"
	"cmp"
	"path"
	"slices"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// fullScore is the similarity of equal files. Git counts up to it too, so that rounding
	// gives the same.
	fullScore = 60000
	// minScore is how similar files have to be to take one for the other under a new name.
	minScore = fullScore / 2
	// minNameScore is the same if only these two files have their name.
	minNameScore = minScore + (fullScore-minScore)/2
	// maxRenamePairs bounds how many files are compared with each other.
	maxRenamePairs = 1000 * 1000
	// candidatesPerFile is how many of the most similar files are kept for each.
	candidatesPerFile = 4
)

// rename is a file that is gone, and a new one that it became. Both are places in a list of
// changes.
type rename struct{ from, to, score int }

// renames is the search for files with a new name.
type renames struct {
	o        *objects
	changes  []change
	from, to []int // places of files that are gone or new, without those that were found
	found    []rename
	prints   map[OID]fingerprint
}

// findRenames returns which of the new files were another one before. Only files that
// wanted returns true for are compared with similar ones, if it isn't nil. Empty files count
// if empty is set.
func (o *objects) findRenames(changes []change, empty bool, wanted func(path string) bool) ([]rename, error) {
	r := &renames{o: o, changes: changes, prints: map[OID]fingerprint{}}
	for i, c := range changes {
		switch {
		case !empty && (c.old.id == emptyBlob || c.new.id == emptyBlob):
		case !c.new.exists():
			r.from = append(r.from, i)
		case !c.old.exists():
			r.to = append(r.to, i)
		}
	}
	defer r.free()
	if len(r.from) == 0 || len(r.to) == 0 {
		return nil, nil
	}
	r.sameContent()
	// What is left can only be found by reading the files.
	r.from = slices.DeleteFunc(r.from, func(i int) bool {
		return changes[i].old.kind() != 0o100000 || wanted != nil && !wanted(changes[i].path)
	})
	r.to = slices.DeleteFunc(r.to, func(i int) bool { return changes[i].new.kind() != 0o100000 })
	if err := r.sameName(); err != nil {
		return nil, err
	}
	if len(r.from)*len(r.to) <= maxRenamePairs {
		if err := r.similar(); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(r.found, func(a, b rename) int { return cmp.Compare(a.to, b.to) })
	return r.found, nil
}

func (r *renames) free() {
	for _, p := range r.prints {
		r.o.mem.shrink(p.memory())
	}
}

func (r *renames) match(from, to, score int) {
	r.found = append(r.found, rename{from, to, score})
	r.from = slices.DeleteFunc(r.from, func(i int) bool { return i == from })
	r.to = slices.DeleteFunc(r.to, func(i int) bool { return i == to })
}

func (r *renames) sameBase(from, to int) bool {
	return path.Base(r.changes[from].path) == path.Base(r.changes[to].path)
}

// sameContent finds files that only changed their name.
func (r *renames) sameContent() {
	byID := map[OID][]int{}
	for _, i := range r.from {
		byID[r.changes[i].old.id] = append(byID[r.changes[i].old.id], i)
	}
	used := map[int]bool{}
	var left []int
	for _, to := range r.to {
		best := -1
		for _, from := range byID[r.changes[to].new.id] {
			a, b := r.changes[from].old, r.changes[to].new
			if used[from] || a.mode != b.mode && (a.kind() != 0o100000 || b.kind() != 0o100000) {
				continue
			}
			if best < 0 || !r.sameBase(best, to) && r.sameBase(from, to) {
				best = from
			}
		}
		if best < 0 {
			left = append(left, to)
			continue
		}
		used[best] = true
		r.found = append(r.found, rename{best, to, fullScore})
	}
	r.to = left
	r.from = slices.DeleteFunc(r.from, func(i int) bool { return used[i] })
}

// sameName finds files that moved to another directory, if no other file has their name.
func (r *renames) sameName() error {
	unique := func(places []int) map[string]int {
		out := map[string]int{}
		for _, i := range places {
			name := path.Base(r.changes[i].path)
			if _, ok := out[name]; ok {
				i = -1
			}
			out[name] = i
		}
		return out
	}
	to := unique(r.to)
	from := unique(r.from)
	for _, i := range slices.Clone(r.from) {
		name := path.Base(r.changes[i].path)
		j, ok := to[name]
		if !ok || j < 0 || from[name] != i {
			continue
		}
		score, err := r.score(i, j, minNameScore)
		if err != nil {
			return err
		}
		if score >= minNameScore {
			r.match(i, j, score)
		}
	}
	return nil
}

// similar finds the rest: the most similar files first.
func (r *renames) similar() error {
	var all []rename
	for _, to := range r.to {
		var best []rename
		for _, from := range r.from {
			score, err := r.score(from, to, minScore)
			if err != nil {
				return err
			}
			if score >= minScore {
				best = append(best, rename{from, to, score})
			}
		}
		slices.SortStableFunc(best, r.better)
		all = append(all, best[:min(len(best), candidatesPerFile)]...)
	}
	slices.SortStableFunc(all, r.better)
	used := map[int]bool{}
	for _, c := range all {
		// A place is either of a file that is gone or of a new one.
		if !used[c.from] && !used[c.to] {
			used[c.from], used[c.to] = true, true
			r.found = append(r.found, c)
		}
	}
	return nil
}

func (r *renames) better(a, b rename) int {
	if c := cmp.Compare(b.score, a.score); c != 0 {
		return c
	}
	switch x, y := r.sameBase(a.from, a.to), r.sameBase(b.from, b.to); {
	case x && !y:
		return -1
	case y && !x:
		return 1
	}
	return 0
}

// score returns how similar two files are, or 0 if it is less than least for sure.
func (r *renames) score(from, to, least int) (int, error) {
	a, b := r.changes[from].old.id, r.changes[to].new.id
	sizeA, err := r.o.blobSize(a)
	if err != nil {
		return 0, err
	}
	sizeB, err := r.o.blobSize(b)
	if err != nil {
		return 0, err
	}
	large, small := max(sizeA, sizeB), min(sizeA, sizeB)
	if small == 0 || large >= largeFile || large*(fullScore-int64(least)) < (large-small)*fullScore {
		return 0, nil
	}
	x, err := r.fingerprint(a)
	if err != nil {
		return 0, err
	}
	y, err := r.fingerprint(b)
	if err != nil {
		return 0, err
	}
	return int(x.common(y) * fullScore / large), nil
}

// fingerprint has how many bytes of a file are in parts with the same hash. A part is a
// line, or 64 bytes of a longer one.
type fingerprint []printedPart

type printedPart struct {
	hash  uint64
	bytes int64
}

func (p fingerprint) memory() int64 { return int64(cap(p)) * 16 }

func (r *renames) fingerprint(id OID) (fingerprint, error) {
	if p, ok := r.prints[id]; ok {
		return p, nil
	}
	data, err := r.o.read(id, Blob)
	if err != nil {
		return nil, err
	}
	defer r.o.done(data)
	p := printOf(data)
	if err := r.o.mem.grow(p.memory()); err != nil {
		return nil, err
	}
	r.prints[id] = p
	return p, nil
}

func printOf(data []byte) fingerprint {
	const longest = 64
	const offset, prime = 14695981039346656037, 1099511628211 // FNV-1a
	text := !isBinary(data)
	counts := map[uint64]int64{}
	hash, n := uint64(offset), int64(0)
	for i, c := range data {
		if text && c == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			continue // only the line breaks differ
		}
		hash = (hash ^ uint64(c)) * prime
		if n++; n == longest || c == '\n' {
			counts[hash] += n
			hash, n = offset, 0
		}
	}
	if n > 0 {
		counts[hash] += n
	}
	p := make(fingerprint, 0, len(counts))
	for h, n := range counts {
		p = append(p, printedPart{h, n})
	}
	slices.SortFunc(p, func(a, b printedPart) int { return cmp.Compare(a.hash, b.hash) })
	return p
}

// common returns how many bytes two files have in common.
func (p fingerprint) common(other fingerprint) (n int64) {
	for len(p) > 0 && len(other) > 0 {
		switch a, b := p[0], other[0]; {
		case a.hash < b.hash:
			p = p[1:]
		case a.hash > b.hash:
			other = other[1:]
		default:
			n += min(a.bytes, b.bytes)
			p, other = p[1:], other[1:]
		}
	}
	return n
}

// isBinary looks at the start of a file, like Git.
func isBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), domain.BinarySniffBytes)], 0) >= 0
}
