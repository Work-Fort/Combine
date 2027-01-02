package objectgit

import (
	"container/heap"
	"slices"
	"strings"
)

// commitQueue has the newest commit first, and of those with the same time the one that was
// added first.
type commitQueue struct {
	items []queuedCommit
	added int
}

type queuedCommit struct {
	*node
	order int
}

func (q *commitQueue) Len() int { return len(q.items) }
func (q *commitQueue) Less(i, j int) bool {
	a, b := q.items[i], q.items[j]
	return a.time > b.time || a.time == b.time && a.order < b.order
}
func (q *commitQueue) Swap(i, j int) { q.items[i], q.items[j] = q.items[j], q.items[i] }

// Push implements heap.Interface. Use put.
func (q *commitQueue) Push(x any) { q.items = append(q.items, x.(queuedCommit)) }

// Pop implements heap.Interface. Use take.
func (q *commitQueue) Pop() any {
	last := q.items[len(q.items)-1]
	q.items = q.items[:len(q.items)-1]
	return last
}

func (q *commitQueue) put(n *node) {
	q.added++
	heap.Push(q, queuedCommit{n, q.added})
}
func (q *commitQueue) take() *node { return heap.Pop(q).(queuedCommit).node }

// walkFlags are marks of a commit during one walk.
type walkFlags uint8

const (
	walkSeen     walkFlags = 1 << iota
	walkExcluded           // reachable from what is excluded
	walkBottom             // named as excluded
	walkSame               // doesn't change the path
)

// A walk goes through the history of some commits, newest first.
type walk struct {
	o        *objects
	path     *treePath // nil for all commits
	flags    map[OID]walkFlags
	followed map[OID][]OID // the parents of commits that don't change the path
	queue    commitQueue
}

// walkHistory calls fn for the commits that include reaches and exclude doesn't, newest first,
// until it returns false. With a path, these are only the commits that changed it: like
// Git, it follows a merge only to a parent that has the same there, if there is one.
func (o *objects) walkHistory(include, exclude []OID, path *treePath, fn func(*node) (bool, error)) error {
	w := &walk{o: o, path: path, flags: map[OID]walkFlags{}, followed: map[OID][]OID{}}
	for _, tip := range []struct {
		ids   []OID
		flags walkFlags
	}{{include, walkSeen}, {exclude, walkSeen | walkExcluded | walkBottom}} {
		for _, id := range tip.ids {
			n, err := o.node(id)
			if err != nil {
				return err
			}
			if w.flags[id]&walkSeen == 0 {
				w.queue.put(n)
			}
			w.flags[id] |= tip.flags
		}
	}
	if len(exclude) > 0 {
		return w.limited(fn)
	}
	for w.queue.Len() > 0 {
		n := w.queue.take()
		if err := w.expand(n); err != nil {
			return err
		}
		if w.flags[n.id]&walkSame != 0 {
			continue
		}
		if more, err := fn(n); err != nil || !more {
			return err
		}
	}
	return nil
}

// limited is the walk with excluded commits. None is known to count until the excluded ones
// were followed back past it.
func (w *walk) limited(fn func(*node) (bool, error)) error {
	// Clocks differ, so a few more commits are looked at after everything seems done.
	const slop = 5
	left := slop
	var found []*node
	for w.queue.Len() > 0 {
		n := w.queue.take()
		if err := w.expand(n); err != nil {
			return err
		}
		if w.flags[n.id]&walkExcluded == 0 {
			found = append(found, n)
			continue
		}
		switch {
		case w.queue.Len() == 0:
			left = 0
		case len(found) > 0 && found[len(found)-1].time <= w.queue.items[0].time, w.undecided():
			left = slop
		default:
			left--
		}
		if left == 0 {
			break
		}
	}
	for _, n := range found {
		if w.flags[n.id]&(walkExcluded|walkSame) != 0 {
			continue
		}
		if more, err := fn(n); err != nil || !more {
			return err
		}
	}
	return nil
}

// undecided reports whether a commit that still may count is waiting.
func (w *walk) undecided() bool {
	return slices.ContainsFunc(w.queue.items, func(c queuedCommit) bool { return w.flags[c.id]&walkExcluded == 0 })
}

// expand adds the parents of a commit to the queue.
func (w *walk) expand(n *node) error {
	parents := n.parents
	excluded := w.flags[n.id]&walkExcluded != 0
	if w.path != nil && !excluded {
		var err error
		if parents, err = w.simplify(n); err != nil {
			return err
		}
	}
	for _, id := range parents {
		if excluded {
			w.exclude(id)
		}
		if w.flags[id]&walkSeen != 0 {
			continue
		}
		p, err := w.o.node(id)
		if err != nil {
			return err
		}
		w.flags[id] |= walkSeen
		w.queue.put(p)
	}
	return nil
}

// exclude marks a commit, and what it reaches as far as that is known already.
func (w *walk) exclude(id OID) {
	todo := []OID{id}
	for len(todo) > 0 {
		id := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if w.flags[id]&walkExcluded != 0 {
			continue
		}
		w.flags[id] |= walkExcluded
		if n, ok := w.o.nodes[id]; ok && w.flags[id]&walkSeen != 0 {
			todo = append(todo, n.parents...)
		}
	}
}

// simplify compares what is at the path with each parent, and returns the parents to follow.
func (w *walk) simplify(n *node) ([]OID, error) {
	here, err := w.o.lookup(n.tree, w.path)
	if err != nil {
		return nil, err
	}
	if len(n.parents) == 0 {
		if here == (treeEntry{}) {
			w.flags[n.id] |= walkSame
		}
		return nil, nil
	}
	// The excluded parents only count if all of them are.
	changed, relevant, excludedChanged := false, false, false
	for i, id := range n.parents {
		p, err := w.o.node(id)
		if err != nil {
			return nil, err
		}
		there, err := w.o.lookup(p.tree, w.path)
		if err != nil {
			return nil, err
		}
		counts := w.flags[id]&(walkExcluded|walkBottom) != walkExcluded
		relevant = relevant || counts
		if here.mode != there.mode || here.id != there.id {
			changed = changed || counts
			excludedChanged = excludedChanged || !counts
			continue
		}
		if counts {
			w.flags[n.id] |= walkSame
			return n.parents[i : i+1], nil
		}
	}
	if relevant && !changed || !relevant && !excludedChanged {
		w.flags[n.id] |= walkSame
	}
	return n.parents, nil
}

// Marks of a commit while common ancestors are looked for.
const (
	reachedByOne walkFlags = 1 << iota
	reachedByOthers
	belowCommon // an ancestor of a common ancestor
	isCommon
)

// paint marks what one and others reach, back to where nothing new can be found.
func (o *objects) paint(one OID, others []OID) (marks map[OID]walkFlags, common []*node, err error) {
	marks = map[OID]walkFlags{one: reachedByOne}
	var q commitQueue
	for i, id := range append([]OID{one}, others...) {
		n, err := o.node(id)
		if err != nil {
			return nil, nil, err
		}
		if i > 0 {
			marks[id] |= reachedByOthers
		}
		q.put(n)
	}
	for slices.ContainsFunc(q.items, func(c queuedCommit) bool { return marks[c.id]&belowCommon == 0 }) {
		n := q.take()
		pass := marks[n.id] &^ isCommon
		if pass == reachedByOne|reachedByOthers {
			if marks[n.id]&isCommon == 0 {
				marks[n.id] |= isCommon
				common = append(common, n)
			}
			pass |= belowCommon
		}
		for _, id := range n.parents {
			if marks[id]&pass == pass {
				continue
			}
			p, err := o.node(id)
			if err != nil {
				return nil, nil, err
			}
			marks[id] |= pass
			q.put(p)
		}
	}
	return marks, common, nil
}

// isAncestor reports whether descendant reaches ancestor.
func (o *objects) isAncestor(ancestor, descendant OID) (bool, error) {
	if ancestor == descendant {
		return true, nil
	}
	marks, _, err := o.paint(ancestor, []OID{descendant})
	return marks[ancestor]&reachedByOthers != 0, err
}

// mergeBases returns the best common ancestors, newest first: those that no other common
// ancestor reaches.
func (o *objects) mergeBases(a, b OID) ([]OID, error) {
	if a == b {
		return []OID{a}, nil
	}
	marks, common, err := o.paint(a, []OID{b})
	if err != nil {
		return nil, err
	}
	common = slices.DeleteFunc(common, func(n *node) bool { return marks[n.id]&belowCommon != 0 })
	slices.SortStableFunc(common, func(a, b *node) int {
		switch {
		case a.time > b.time:
			return -1
		case a.time < b.time:
			return 1
		}
		return 0
	})
	var best []OID
	for i, n := range common {
		redundant := false
		for j, other := range common {
			if i == j {
				continue
			}
			if redundant, err = o.isAncestor(n.id, other.id); err != nil {
				return nil, err
			} else if redundant {
				break
			}
		}
		if !redundant {
			best = append(best, n.id)
		}
	}
	return best, nil
}

// toReplay returns the commits without merges that head reaches and base doesn't, parents
// first, and otherwise in the order in which Git replays them.
func (o *objects) toReplay(base, head OID) ([]OID, error) {
	var found []*node
	children := map[OID]int{} // that aren't in the order yet
	err := o.walkHistory([]OID{head}, []OID{base}, nil, func(n *node) (bool, error) {
		found = append(found, n)
		children[n.id] = 0
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	for _, n := range found {
		for _, p := range n.parents {
			if _, ok := children[p]; ok {
				children[p]++
			}
		}
	}
	var stack, order []OID
	for _, n := range slices.Backward(found) {
		if children[n.id] == 0 {
			stack = append(stack, n.id)
		}
	}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		n := o.nodes[id]
		if len(n.parents) < 2 {
			order = append(order, id)
		}
		for _, p := range n.parents {
			if count, ok := children[p]; ok {
				if children[p] = count - 1; count == 1 {
					stack = append(stack, p)
				}
			}
		}
	}
	slices.Reverse(order)
	return order, nil
}

// shortID returns the start of an ID that Git would show: longer in a large repository, and
// long enough to be unique.
func (o *objects) shortID(id OID) (string, error) {
	var count int64
	for _, p := range o.view.packs {
		count += p.idx.count
	}
	bits := 0
	for ; count > 0; count >>= 1 {
		bits++
	}
	n := max(7, (bits+1)/2)
	for _, p := range o.view.packs {
		at, err := p.idx.lowerBound(o.ctx, id)
		if err != nil {
			return "", err
		}
		for _, near := range []int64{at - 1, at, at + 1} {
			if near < 0 || near >= p.idx.count {
				continue
			}
			other, err := p.idx.name(o.ctx, near)
			if err != nil {
				return "", err
			}
			if other != id {
				n = max(n, sharedDigits(id, other)+1)
			}
		}
	}
	return id.String()[:n], nil
}

func sharedDigits(a, b OID) int {
	x, y := a.String(), b.String()
	n := 0
	for n < len(x) && x[n] == y[n] {
		n++
	}
	return n
}

// withPrefix returns the IDs of objects that start with some digits, up to limit.
func (o *objects) withPrefix(digits string, limit int) ([]OID, error) {
	first, ok := ParseOID(digits + strings.Repeat("0", 2*len(OID{})-len(digits)))
	if !ok {
		return nil, nil
	}
	var found []OID
	for _, p := range o.view.packs {
		at, err := p.idx.lowerBound(o.ctx, first)
		if err != nil {
			return nil, err
		}
		for ; at < p.idx.count && len(found) < limit; at++ {
			id, err := p.idx.name(o.ctx, at)
			if err != nil {
				return nil, err
			}
			if !strings.HasPrefix(id.String(), digits) {
				break
			}
			if !slices.Contains(found, id) {
				found = append(found, id)
			}
		}
	}
	return found, nil
}
