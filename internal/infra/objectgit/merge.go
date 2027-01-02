package objectgit

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// maxVirtualMerges bounds how many merges are made only to have one base for two branches
// that were merged into each other many times.
const maxVirtualMerges = 100

// A treeMerge merges the changes of two sides since a base, like git merge-tree does: files
// that got a new name on one side are changed there by the other.
type treeMerge struct {
	o *objects
	// virtual is set for a merge that only makes a base. It can't fail: what conflicts
	// becomes a text that neither side has, or stays as it was in the base.
	virtual bool
	conflicts
}

// conflicts are the first reason why two sides don't merge.
type conflicts struct{ first string }

func (c *conflicts) addf(format string, args ...any) {
	if c.first == "" {
		c.first = fmt.Sprintf(format, args...)
	}
}

// mergeTrees returns the tree with the changes from base to each of two trees. It returns
// domain.ErrMergeConflict if they don't go together.
func (o *objects) mergeTrees(base, ours, theirs OID, virtual bool) (OID, error) {
	switch {
	case ours == theirs || theirs == base:
		return ours, nil
	case ours == base:
		return theirs, nil
	}
	m := &treeMerge{o: o, virtual: virtual}
	id, err := m.merge(base, ours, theirs)
	if err == nil && m.first != "" && !virtual {
		err = fmt.Errorf("%w: %s", domain.ErrMergeConflict, m.first)
	}
	return id, err
}

// side is what one side changed, by path.
type side struct {
	tree    OID
	changes map[string]change
	// became has the new names of files, and was the old ones.
	became, was map[string]string
}

func (m *treeMerge) merge(base, ours, theirs OID) (OID, error) {
	var sides [2]*side
	var lists [2][]change
	for i, tree := range []OID{ours, theirs} {
		changes, err := m.o.diffTrees(base, tree)
		if err != nil {
			return OID{}, err
		}
		lists[i] = changes
		sides[i] = &side{tree: tree, changes: make(map[string]change, len(changes)), became: map[string]string{}, was: map[string]string{}}
		for _, c := range changes {
			sides[i].changes[c.path] = c
		}
	}
	for i, s := range sides {
		if err := m.findNames(s, lists[i], sides[1-i], lists[1-i]); err != nil {
			return OID{}, err
		}
	}
	// What is different from our tree in the end.
	result := map[string]treeEntry{}
	if err := m.mergeNames(sides[0], sides[1], result); err != nil {
		return OID{}, err
	}
	for _, p := range sortedPaths(sides[1].changes) {
		theirs := sides[1].changes[p]
		ours, both := sides[0].changes[p]
		if !both {
			result[p] = theirs.new
			continue
		}
		e, err := m.mergeEntry(p, ours.old, ours.new, theirs.new)
		if err != nil {
			return OID{}, err
		}
		result[p] = e
	}

	edits := make([]edit, 0, len(result))
	for p, e := range result {
		edits = append(edits, edit{p, e})
	}
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.path, b.path) })
	top, ok, err := m.o.editTree(treeEntry{mode: domain.GitModeDirectory, id: ours}, edits)
	if err != nil {
		return OID{}, err
	}
	if !ok {
		m.conflicts.addf("a file and a directory have the same name")
		if m.virtual {
			return base, nil
		}
	}
	if !top.exists() {
		return emptyTree, nil
	}
	return top.id, nil
}

func sortedPaths(changes map[string]change) []string {
	paths := make([]string, 0, len(changes))
	for p := range changes {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths
}

// findNames finds the files that have a new name on one side, as far as it matters for what
// the other side did.
func (m *treeMerge) findNames(s *side, changes []change, other *side, otherChanges []change) error {
	// Directories in which the other side has new files. If this side moved such a
	// directory, it isn't clear where they belong.
	grown := map[string]bool{}
	for _, c := range otherChanges {
		if c.old.exists() {
			continue
		}
		for dir := path.Dir(c.path); dir != "." && !grown[dir]; dir = path.Dir(dir) {
			grown[dir] = true
		}
	}
	inGrown := func(p string) bool {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			if grown[dir] {
				return true
			}
		}
		return false
	}
	matters := func(p string) bool {
		_, changed := other.changes[p]
		return changed || inGrown(p)
	}
	if !slices.ContainsFunc(changes, func(c change) bool { return !c.new.exists() && matters(c.path) }) {
		return nil
	}
	found, err := m.o.findRenames(changes, false, matters)
	if err != nil {
		return err
	}
	moved := map[string]bool{} // directories
	for _, r := range found {
		from, to := changes[r.from].path, changes[r.to].path
		s.became[from], s.was[to] = to, from
		// A directory moved with its file, and so did those above it as long as their
		// names are the same.
		a, b := path.Dir(from), path.Dir(to)
		for a != b && a != "." {
			moved[a] = true
			if b == "." || path.Base(a) != path.Base(b) {
				break
			}
			a, b = path.Dir(a), path.Dir(b)
		}
	}
	for dir := range moved {
		if !grown[dir] {
			continue
		}
		left, err := m.o.lookup(s.tree, &treePath{parts: strings.Split(dir, "/"), dirOnly: true})
		if err != nil {
			return err
		}
		if !left.exists() {
			m.conflicts.addf("one side moved the directory %s, and the other one added files to it", dir)
		}
	}
	return nil
}

// mergeNames merges the files that have a new name on a side, and takes them out of the
// changes, so that the rest can be merged by path.
func (m *treeMerge) mergeNames(ours, theirs *side, result map[string]treeEntry) error {
	for i, s := range []*side{ours, theirs} {
		other := theirs
		if i == 1 {
			other = ours
		}
		froms := make([]string, 0, len(s.became))
		for from := range s.became {
			froms = append(froms, from)
		}
		slices.Sort(froms)
		for _, from := range froms {
			to := s.became[from]
			there, changed := other.changes[from]
			if !changed {
				continue // it only moved
			}
			here := s.changes[to]
			if !there.new.exists() {
				otherTo, ok := other.became[from]
				switch {
				case ok && otherTo == to:
					if i == 1 {
						continue // done for the other side
					}
					e, err := m.mergeEntry(to, there.old, here.new, other.changes[to].new)
					if err != nil {
						return err
					}
					delete(ours.changes, to)
					delete(theirs.changes, to)
					result[to] = e
				case ok:
					m.conflicts.addf("%s became %s on one side, and %s on the other", from, to, otherTo)
				default:
					m.conflicts.addf("%s became %s on one side, and the other one deleted it", from, to)
				}
				continue
			}
			if there.new.kind() != there.old.kind() {
				// What is there now isn't the file that moved.
				m.conflicts.addf("%s became %s on one side, and something else took its place on the other", from, to)
				continue
			}
			a, b := here.new, there.new
			if i == 1 {
				a, b = b, a
			}
			e, err := m.mergeEntry(to, there.old, a, b)
			if err != nil {
				return err
			}
			// The change moves along with the file.
			here.new = e
			s.changes[to] = here
			delete(other.changes, from)
			if i == 0 {
				// Our tree has the file without their change, unless they also have
				// something there, which is merged later.
				if _, ok := theirs.changes[to]; !ok {
					result[to] = e
				}
			}
		}
	}
	return nil
}

// mergeEntry merges what two sides have at a path, any of which may be none.
func (m *treeMerge) mergeEntry(p string, base, ours, theirs treeEntry) (treeEntry, error) {
	switch {
	case ours.same(theirs), theirs.same(base):
		return ours, nil
	case ours.same(base):
		return theirs, nil
	case !ours.exists() || !theirs.exists():
		m.conflicts.addf("one side changed %s, and the other one deleted it", p)
		return base, nil
	case ours.kind() != theirs.kind() || base.exists() && base.kind() != ours.kind():
		m.conflicts.addf("%s is of different types", p)
		return base, nil
	}
	out := ours
	switch {
	case ours.mode == theirs.mode, theirs.mode == base.mode:
	case ours.mode == base.mode:
		out.mode = theirs.mode
	default:
		m.conflicts.addf("%s has different modes", p)
	}
	switch {
	case ours.id == theirs.id, base.exists() && theirs.id == base.id:
	case base.exists() && ours.id == base.id:
		out.id = theirs.id
	case ours.kind() != 0o100000:
		// Links and submodules have no lines.
		m.conflicts.addf("both sides changed %s", p)
		if base.exists() {
			out.id = base.id
		}
	default:
		id, err := m.mergeFile(p, base, ours.id, theirs.id)
		if err != nil {
			return treeEntry{}, err
		}
		out.id = id
	}
	return out, nil
}

// mergeFile merges the lines of a file. base may be none.
func (m *treeMerge) mergeFile(p string, base treeEntry, ours, theirs OID) (OID, error) {
	var files [3]fileContent
	binary := false
	for i, e := range []treeEntry{base, {mode: domain.GitModeFile, id: ours}, {mode: domain.GitModeFile, id: theirs}} {
		c, free, err := m.o.content(e)
		if err != nil {
			return OID{}, err
		}
		defer free()
		files[i] = c
		binary = binary || c.binary
	}
	if binary {
		m.conflicts.addf("both sides changed the binary file %s", p)
		if base.exists() {
			return base.id, nil
		}
		return ours, nil
	}
	merged, clean := mergeLines(files[0].lines, files[1].lines, files[2].lines)
	if !clean {
		m.conflicts.addf("both sides changed the same lines of %s", p)
		if !m.virtual {
			return ours, nil
		}
	}
	return m.o.add(Blob, merged)
}

// mergeLines makes the changes of both sides to a file. Where they touch, both have to make
// the same of it. Otherwise the result has both, between markers.
func mergeLines(base, ours, theirs [][]byte) (merged []byte, clean bool) {
	clean = true
	a, b := diffLines(base, ours, false), diffLines(base, theirs, false)
	var out bytes.Buffer
	write := func(lines [][]byte) {
		for _, l := range lines {
			out.Write(l)
		}
	}
	at := 0
	// How far the place of a line in a side is from the one in the base.
	shiftA, shiftB := 0, 0
	for len(a) > 0 || len(b) > 0 {
		// A group of changes that touch each other.
		start, end := len(base), 0
		if len(a) > 0 {
			start, end = a[0].a0, a[0].a1
		}
		if len(b) > 0 && (len(a) == 0 || b[0].a0 < start) {
			start, end = b[0].a0, b[0].a1
		}
		nA, nB := 0, 0
		nextA, nextB := shiftA, shiftB
		for {
			if nA < len(a) && a[nA].a0 <= end {
				end = max(end, a[nA].a1)
				nextA += (a[nA].b1 - a[nA].b0) - (a[nA].a1 - a[nA].a0)
				nA++
			} else if nB < len(b) && b[nB].a0 <= end {
				end = max(end, b[nB].a1)
				nextB += (b[nB].b1 - b[nB].b0) - (b[nB].a1 - b[nB].a0)
				nB++
			} else {
				break
			}
		}
		write(base[at:start])
		ourLines, theirLines := ours[start+shiftA:end+nextA], theirs[start+shiftB:end+nextB]
		switch {
		case nB == 0:
			write(ourLines)
		case nA == 0, slices.EqualFunc(ourLines, theirLines, bytes.Equal):
			write(theirLines)
		default:
			clean = false
			out.WriteString("<<<<<<<<< ours\n")
			write(ourLines)
			out.WriteString("\n=========\n")
			write(theirLines)
			out.WriteString("\n>>>>>>>>> theirs\n")
		}
		at, shiftA, shiftB = end, nextA, nextB
		a, b = a[nA:], b[nB:]
	}
	write(base[at:])
	return out.Bytes(), clean
}

// errUnrelated is for branches without a common commit, which Git doesn't merge either.
var errUnrelated = errors.New("the branches have no common history")

// mergeCommits returns the tree of two commits merged.
func (o *objects) mergeCommits(ours, theirs OID) (OID, error) {
	a, err := o.node(ours)
	if err != nil {
		return OID{}, err
	}
	b, err := o.node(theirs)
	if err != nil {
		return OID{}, err
	}
	left := maxVirtualMerges
	base, err := o.mergeBase(a, b, &left)
	if err != nil {
		return OID{}, err
	}
	if base == nil {
		return OID{}, errUnrelated
	}
	return o.mergeTrees(base.tree, a.tree, b.tree, false)
}

// mergeBase returns what two commits are merged on, or nil if they have nothing in common.
// If there are several best common ancestors, it is a merge of them that nobody sees.
func (o *objects) mergeBase(a, b *node, left *int) (*node, error) {
	bases, err := o.mergeBases(a.id, b.id)
	if err != nil || len(bases) == 0 {
		return nil, err
	}
	slices.Reverse(bases) // the oldest first
	merged, err := o.node(bases[0])
	if err != nil {
		return nil, err
	}
	for _, id := range bases[1:] {
		if *left--; *left < 0 {
			return nil, fmt.Errorf("%w: the branches were merged into each other too often", domain.ErrGitLimit)
		}
		next, err := o.node(id)
		if err != nil {
			return nil, err
		}
		base, err := o.mergeBase(merged, next, left)
		if err != nil {
			return nil, err
		}
		baseTree := emptyTree
		if base != nil {
			baseTree = base.tree
		}
		tree, err := o.mergeTrees(baseTree, merged.tree, next.tree, true)
		if err != nil {
			return nil, err
		}
		// It gets an ID that no commit has, to find its own common ancestors.
		virtual := &node{tree: tree, parents: []OID{merged.id, next.id}, time: max(merged.time, next.time)}
		if virtual.id, err = hashObject(Commit, fmt.Appendf(nil, "virtual %s %s %s", tree, merged.id, next.id)); err != nil {
			return nil, err
		}
		if err := o.mem.grow(nodeMemory); err != nil {
			return nil, err
		}
		o.nodes[virtual.id] = virtual
		merged = virtual
	}
	return merged, nil
}
