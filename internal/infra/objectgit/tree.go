package objectgit

import (
	"bytes"
	"cmp"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// treeEntry is an entry of a tree with a mode that Git writes. The zero value is none.
type treeEntry struct {
	name string
	mode domain.GitFileMode
	id   OID
}

func (e treeEntry) exists() bool { return e.mode != 0 }
func (e treeEntry) isDir() bool  { return e.mode == domain.GitModeDirectory }

// same ignores the name.
func (e treeEntry) same(other treeEntry) bool { return e.mode == other.mode && e.id == other.id }

// kind is the mode without permissions.
func (e treeEntry) kind() domain.GitFileMode { return e.mode & 0o170000 }

// sortKey is what Git sorts entries by.
func (e treeEntry) sortKey() string {
	if e.isDir() {
		return e.name + "/"
	}
	return e.name
}

// usualMode returns the mode that Git reads an unusual one as.
func usualMode(m domain.GitFileMode) domain.GitFileMode {
	switch m & 0o170000 {
	case 0o100000:
		if m&0o100 != 0 {
			return domain.GitModeExecutable
		}
		return domain.GitModeFile
	case domain.GitModeSymlink, domain.GitModeDirectory:
		return m & 0o170000
	}
	return domain.GitModeSubmodule
}

// eachEntry calls fn for the entries of a tree as they are stored, until it returns false.
func eachEntry(data []byte, fn func(treeEntry) (bool, error)) error {
	for len(data) > 0 {
		mode, rest, ok := bytes.Cut(data, []byte(" "))
		name, rest, named := bytes.Cut(rest, []byte{0})
		bits, err := strconv.ParseUint(string(mode), 8, 32)
		if !ok || !named || err != nil || len(rest) < len(OID{}) {
			return invalid("damaged tree")
		}
		more, err := fn(treeEntry{string(name), domain.GitFileMode(bits), OID(rest[:20])})
		if err != nil || !more {
			return err
		}
		data = rest[20:]
	}
	return nil
}

// tree returns the entries of a tree. Their memory is free after free.
func (o *objects) tree(id OID) (entries []treeEntry, free func(), err error) {
	data, err := o.read(id, Tree)
	if err != nil {
		return nil, nil, err
	}
	// The entries take more than the tree, whose own data isn't needed after this.
	charge := int64(2*len(data)) + 64
	if err := o.mem.grow(charge); err != nil {
		o.done(data)
		return nil, nil, err
	}
	o.done(data)
	err = eachEntry(data, func(e treeEntry) (bool, error) {
		e.mode = usualMode(e.mode)
		entries = append(entries, e)
		return true, nil
	})
	if err != nil {
		o.mem.shrink(charge)
		return nil, nil, fmt.Errorf("read %s: %w", id, err)
	}
	return entries, func() { o.mem.shrink(charge) }, nil
}

// addTree makes a tree and returns its entry, or none if it is empty.
func (o *objects) addTree(entries []treeEntry) (treeEntry, error) {
	if len(entries) == 0 {
		return treeEntry{}, nil
	}
	slices.SortFunc(entries, func(a, b treeEntry) int { return cmp.Compare(a.sortKey(), b.sortKey()) })
	var b bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&b, "%o %s\x00%s", uint32(e.mode), e.name, e.id[:])
	}
	id, err := o.add(Tree, b.Bytes())
	return treeEntry{mode: domain.GitModeDirectory, id: id}, err
}

// treePath is a path in a tree, as Git takes it from a user.
type treePath struct {
	parts   []string
	dirOnly bool // it ends in a slash
}

// parseTreePath returns false for a path outside of the repository.
func parseTreePath(s string) (*treePath, bool) {
	clean := path.Clean(s)
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(s, "\x00") {
		return nil, false
	}
	p := &treePath{dirOnly: strings.HasSuffix(s, "/")}
	if clean != "." {
		p.parts = strings.Split(clean, "/")
	}
	return p, true
}

// lookup returns what is at a path, without its name, or the zero value.
func (o *objects) lookup(top OID, p *treePath) (treeEntry, error) {
	at := treeEntry{mode: domain.GitModeDirectory, id: top}
	for _, part := range p.parts {
		if !at.isDir() {
			return treeEntry{}, nil
		}
		data, err := o.read(at.id, Tree)
		if err != nil {
			return treeEntry{}, err
		}
		var next treeEntry
		err = eachEntry(data, func(e treeEntry) (bool, error) {
			if e.name != part {
				return true, nil
			}
			next = treeEntry{mode: usualMode(e.mode), id: e.id}
			return false, nil
		})
		o.done(data)
		if err != nil {
			return treeEntry{}, fmt.Errorf("read %s: %w", at.id, err)
		}
		if !next.exists() {
			return treeEntry{}, nil
		}
		at = next
	}
	if p.dirOnly && !at.isDir() || at.isDir() && at.id == emptyTree {
		return treeEntry{}, nil
	}
	return at, nil
}

// change is a file that differs between two trees. One of the entries may be none, and they
// have no names.
type change struct {
	path     string
	old, new treeEntry
}

// diffTrees returns the files that differ between two trees, by path. Equal directories are
// never read.
func (o *objects) diffTrees(from, to OID) ([]change, error) {
	var changes []change
	dir := func(id OID) treeEntry { return treeEntry{mode: domain.GitModeDirectory, id: id} }
	err := o.diffDirs(dir(from), dir(to), "", func(c change) error {
		if err := o.mem.grow(changeMemory + int64(len(c.path))); err != nil {
			return err
		}
		changes = append(changes, c)
		return nil
	})
	return changes, err
}

// diffDirs compares two directories, either of which may be none. prefix is empty or ends in
// a slash.
func (o *objects) diffDirs(from, to treeEntry, prefix string, fn func(change) error) error {
	if from.same(to) {
		return nil
	}
	var lists [2][]treeEntry
	for i, d := range []treeEntry{from, to} {
		if !d.exists() {
			continue
		}
		entries, free, err := o.tree(d.id)
		if err != nil {
			return err
		}
		defer free()
		lists[i] = entries
	}
	a, b := lists[0], lists[1]
	for len(a) > 0 || len(b) > 0 {
		var x, y treeEntry
		order := 0
		switch {
		case len(a) == 0:
			order = 1
		case len(b) == 0:
			order = -1
		default:
			order = cmp.Compare(a[0].sortKey(), b[0].sortKey())
		}
		if order <= 0 {
			x, a = a[0], a[1:]
		}
		if order >= 0 {
			y, b = b[0], b[1:]
		}
		name := cmp.Or(x.name, y.name)
		x.name, y.name = "", ""
		if x.same(y) {
			continue
		}
		var err error
		if x.isDir() || y.isDir() { // both, or one of them is none
			err = o.diffDirs(x, y, prefix+name+"/", fn)
		} else {
			err = fn(change{prefix + name, x, y})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// eachFile calls fn for everything in a tree that is no directory, in Git's order, until it
// returns false.
func (o *objects) eachFile(id OID, prefix string, fn func(path string, e treeEntry) (bool, error)) (more bool, err error) {
	entries, free, err := o.tree(id)
	if err != nil {
		return false, err
	}
	defer free()
	for _, e := range entries {
		if e.isDir() {
			more, err = o.eachFile(e.id, prefix+e.name+"/", fn)
		} else {
			more, err = fn(prefix+e.name, e)
		}
		if err != nil || !more {
			return false, err
		}
	}
	return true, nil
}

// edit puts an entry at a path, or removes what is there if the entry is none.
type edit struct {
	path  string
	entry treeEntry
}

// editTree returns a tree with edits, sorted by path, none of which is below another that
// puts something there. ok is false if a file and a directory would have the same name. The
// result is none if nothing is left.
func (o *objects) editTree(dir treeEntry, edits []edit) (result treeEntry, ok bool, err error) {
	if len(edits) == 0 {
		return dir, true, nil
	}
	byName := map[string]treeEntry{}
	if dir.exists() {
		entries, free, err := o.tree(dir.id)
		if err != nil {
			return result, false, err
		}
		defer free()
		for _, e := range entries {
			byName[e.name] = e
		}
	}
	// What happens with the name itself, and below it.
	type change struct {
		self  *treeEntry
		below []edit
	}
	changes := map[string]*change{}
	for _, e := range edits {
		name, rest, inside := strings.Cut(e.path, "/")
		c := changes[name]
		if c == nil {
			c = &change{}
			changes[name] = c
		}
		if inside {
			c.below = append(c.below, edit{rest, e.entry})
		} else {
			c.self = &e.entry
		}
	}
	for name, c := range changes {
		old := byName[name]
		file, sub := old, treeEntry{}
		if old.isDir() {
			file, sub = treeEntry{}, old
		}
		if c.self != nil {
			file = *c.self
		}
		if sub, ok, err = o.editTree(sub, c.below); err != nil || !ok {
			return result, ok, err
		}
		if file.exists() && sub.exists() {
			return result, false, nil
		}
		if sub.exists() {
			file = sub
		}
		if !file.exists() {
			delete(byName, name)
			continue
		}
		file.name = name
		byName[name] = file
	}
	entries := make([]treeEntry, 0, len(byName))
	for _, e := range byName {
		entries = append(entries, e)
	}
	result, err = o.addTree(entries)
	return result, true, err
}
