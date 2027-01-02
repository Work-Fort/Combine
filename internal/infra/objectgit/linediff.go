package objectgit

import (
	"bytes"
	"math"
)

// splitLines returns the lines of a file with their line breaks. Only the last can lack one.
func splitLines(data []byte) [][]byte {
	if len(data) == 0 {
		return nil
	}
	lines := make([][]byte, 0, bytes.Count(data, []byte("\n"))+1)
	for line := range bytes.Lines(data) {
		lines = append(lines, line)
	}
	return lines
}

// lineEdit says that the lines a0 to a1 (exclusive) of the old file became b0 to b1 of the
// new one.
type lineEdit struct{ a0, a1, b0, b1 int }

// diffLines returns what differs between two files, in order. Between two edits there is
// always a line that both files have. With indent, edits that could be at several places go
// where a reader expects them, as in Git's diffs, and otherwise as far down as they can.
func diffLines(a, b [][]byte, indent bool) []lineEdit {
	// Equal lines get the same number.
	numbers := make(map[string]int32, len(a))
	number := func(lines [][]byte) []int32 {
		out := make([]int32, len(lines))
		for i, l := range lines {
			n, ok := numbers[string(l)]
			if !ok {
				n = int32(len(numbers)) //nolint:gosec // files aren't that large
				numbers[string(l)] = n
			}
			out[i] = n
		}
		return out
	}
	x, y := number(a), number(b)
	d := &lineDiffer{goneA: make([]bool, len(x)), goneB: make([]bool, len(y))}
	d.find(x, y, len(numbers))

	slideEdits(x, a, d.goneA, d.goneB, indent)
	slideEdits(y, b, d.goneB, d.goneA, indent)

	var edits []lineEdit
	for i, j := 0, 0; i < len(x) || j < len(y); {
		e := lineEdit{a0: i, b0: j}
		for i < len(x) && d.goneA[i] {
			i++
		}
		for j < len(y) && d.goneB[j] {
			j++
		}
		if e.a1, e.b1 = i, j; e.a1 > e.a0 || e.b1 > e.b0 {
			edits = append(edits, e)
		}
		i++
		j++
	}
	return edits
}

// lineDiffer finds the lines that only one of two files has.
type lineDiffer struct {
	goneA, goneB []bool // the result
	a, b         []int32
	posA, posB   []int // where the lines of a and b are in the files
	// forward and backward have the furthest place on each diagonal.
	forward, backward []int
	shift             int // added to the number of a diagonal
	maxCost           int
}

func (d *lineDiffer) find(a, b []int32, numbers int) {
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	// A line that the other file doesn't have needs no search.
	inA, inB := make([]bool, numbers), make([]bool, numbers)
	for _, n := range a[start:endA] {
		inA[n] = true
	}
	for _, n := range b[start:endB] {
		inB[n] = true
	}
	for i := start; i < endA; i++ {
		if d.goneA[i] = !inB[a[i]]; inB[a[i]] {
			d.a, d.posA = append(d.a, a[i]), append(d.posA, i)
		}
	}
	for i := start; i < endB; i++ {
		if d.goneB[i] = !inA[b[i]]; inA[b[i]] {
			d.b, d.posB = append(d.b, b[i]), append(d.posB, i)
		}
	}
	size := len(d.a) + len(d.b) + 3
	d.forward, d.backward, d.shift = make([]int, size), make([]int, size), len(d.b)+1
	// With more differences than this, a search for the fewest would take too long.
	d.maxCost = max(256, int(math.Sqrt(float64(size))))
	d.compare(0, len(d.a), 0, len(d.b))
}

// compare marks the differences between a[a0:a1] and b[b0:b1].
func (d *lineDiffer) compare(a0, a1, b0, b1 int) {
	for {
		for a0 < a1 && b0 < b1 && d.a[a0] == d.b[b0] {
			a0++
			b0++
		}
		for a0 < a1 && b0 < b1 && d.a[a1-1] == d.b[b1-1] {
			a1--
			b1--
		}
		if a0 == a1 || b0 == b1 {
			break
		}
		x, y := d.middle(a0, a1, b0, b1)
		if x == a0 && y == b0 || x == a1 && y == b1 {
			break // can't be, but must not go on forever
		}
		d.compare(a0, x, b0, y)
		a0, b0 = x, y
	}
	for ; a0 < a1; a0++ {
		d.goneA[d.posA[a0]] = true
	}
	for ; b0 < b1; b0++ {
		d.goneB[d.posB[b0]] = true
	}
}

// middle returns a place that a path with the fewest differences goes through: the one where
// searches from both ends meet (E. Myers, An O(ND) Difference Algorithm, 1986). Both ranges
// have lines, and differ in the first and the last one.
func (d *lineDiffer) middle(a0, a1, b0, b1 int) (x, y int) {
	lowest, highest := a0-b1, a1-b0 // diagonals, which are x-y
	startDiag, endDiag := a0-b0, a1-b1
	odd := (startDiag-endDiag)%2 != 0
	fwd := func(k int) *int { return &d.forward[k+d.shift] }
	bwd := func(k int) *int { return &d.backward[k+d.shift] }
	*fwd(startDiag), *bwd(endDiag) = a0, a1
	fLow, fHigh, bLow, bHigh := startDiag, startDiag, endDiag, endDiag
	for cost := 1; ; cost++ {
		if fLow > lowest {
			fLow--
			*fwd(fLow - 1) = -1
		} else {
			fLow++
		}
		if fHigh < highest {
			fHigh++
			*fwd(fHigh + 1) = -1
		} else {
			fHigh--
		}
		for k := fHigh; k >= fLow; k -= 2 {
			x := max(*fwd(k - 1)+1, *fwd(k + 1))
			for x < a1 && x-k < b1 && d.a[x] == d.b[x-k] {
				x++
			}
			*fwd(k) = x
			if odd && bLow <= k && k <= bHigh && *bwd(k) <= x {
				return x, x - k
			}
		}

		if bLow > lowest {
			bLow--
			*bwd(bLow - 1) = math.MaxInt
		} else {
			bLow++
		}
		if bHigh < highest {
			bHigh++
			*bwd(bHigh + 1) = math.MaxInt
		} else {
			bHigh--
		}
		for k := bHigh; k >= bLow; k -= 2 {
			x := min(*bwd(k - 1), *bwd(k + 1)-1)
			for x > a0 && x-k > b0 && d.a[x-1] == d.b[x-k-1] {
				x--
			}
			*bwd(k) = x
			if !odd && fLow <= k && k <= fHigh && x <= *fwd(k) {
				return x, x - k
			}
		}

		if cost < d.maxCost {
			continue
		}
		// Go on from the place that is furthest from one of the ends.
		bestF, bestB := -1, math.MaxInt
		var fx, fy, bx, by int
		for k := fHigh; k >= fLow; k -= 2 {
			x := min(*fwd(k), a1)
			y := x - k
			if y > b1 {
				x, y = b1+k, b1
			}
			if x+y > bestF {
				bestF, fx, fy = x+y, x, y
			}
		}
		for k := bHigh; k >= bLow; k -= 2 {
			x := max(*bwd(k), a0)
			y := x - k
			if y < b0 {
				x, y = b0+k, b0
			}
			if x+y < bestB {
				bestB, bx, by = x+y, x, y
			}
		}
		if bestF-(a0+b0) > a1+b1-bestB {
			return fx, fy
		}
		return bx, by
	}
}

// slideEdits moves the edits of one file, each of which is a run of gone lines. A run can
// move by a line if the line that it loses at one end is the same as the one that it gets at
// the other. Runs that meet become one. Then each run goes next to one of the other file, if
// it can, so that lines look changed rather than added and removed.
func slideEdits(numbers []int32, lines [][]byte, gone, otherGone []bool, indent bool) {
	// The kept lines are the same in both files. otherRun is whether the other file has gone
	// lines after this many kept ones.
	otherRun := make([]bool, 1, len(otherGone)+1)
	for _, g := range otherGone {
		if g {
			otherRun[len(otherRun)-1] = true
		} else {
			otherRun = append(otherRun, false)
		}
	}
	kept := 0
	for i := 0; i < len(numbers); {
		if !gone[i] {
			kept++
			i++
			continue
		}
		start, end := i, i
		for end < len(numbers) && gone[end] {
			end++
		}
		up := func() {
			start--
			end--
			gone[start], gone[end] = true, false
			kept--
			for start > 0 && gone[start-1] {
				start--
			}
		}
		highest, beside := end, -1
		for size := -1; size != end-start; {
			size = end - start
			for start > 0 && numbers[start-1] == numbers[end-1] {
				up()
			}
			highest, beside = end, -1
			if otherRun[kept] {
				beside = end
			}
			for end < len(numbers) && numbers[start] == numbers[end] {
				gone[start], gone[end] = false, true
				start++
				end++
				kept++
				for end < len(numbers) && gone[end] {
					end++
				}
				if otherRun[kept] {
					beside = end
				}
			}
		}
		switch {
		case highest == end:
		case beside >= 0:
			for end > beside {
				up()
			}
		case indent:
			for best := bestEnd(lines, highest, end, end-start); end > best; {
				up()
			}
		}
		i = end
	}
}

// bestEnd returns where a run of size lines that can end anywhere from lowest to highest
// looks best, judged by how the lines around its two ends are indented.
func bestEnd(lines [][]byte, lowest, highest, size int) int {
	const mostPlaces = 100
	lowest = max(lowest, highest-size-1, highest-mostPlaces)
	best, bestScore := highest, splitScore{}
	for end := lowest; end <= highest; end++ {
		score := splitScore{}
		score.add(lines, end)
		score.add(lines, end-size)
		if end == lowest || !bestScore.less(score) {
			best, bestScore = end, score
		}
	}
	return best
}

// splitScore says how bad it is to split a file at some places.
type splitScore struct{ indent, penalty int }

func (s splitScore) less(other splitScore) bool {
	// How deep it is counts far more than the rest.
	const indentWeight = 60
	order := 0
	if s.indent > other.indent {
		order = 1
	} else if s.indent < other.indent {
		order = -1
	}
	return indentWeight*order+s.penalty-other.penalty < 0
}

// indentOf returns the columns before the text of a line, or -1 if there is no text.
func indentOf(line []byte) int {
	const deepest = 200
	n := 0
	for _, c := range line {
		switch c {
		case ' ':
			n++
		case '\t':
			n += 8 - n%8
		case '\n', '\r', '\v', '\f':
		default:
			return n
		}
		if n >= deepest {
			return deepest
		}
	}
	return -1
}

// add rates a split before the line at a place. The weights are the published ones of Git's
// "indent heuristic", which were fitted to diffs that people rated.
func (s *splitScore) add(lines [][]byte, at int) {
	const mostBlank = 20
	atEnd := at >= len(lines)
	here := -1
	if !atEnd {
		here = indentOf(lines[at])
	}
	before, blankBefore := -1, 0
	for i := at - 1; i >= 0; i-- {
		if before = indentOf(lines[i]); before >= 0 {
			break
		}
		if blankBefore++; blankBefore == mostBlank {
			before = 0
			break
		}
	}
	after, blankAfter := -1, 0
	for i := at + 1; i < len(lines); i++ {
		if after = indentOf(lines[i]); after >= 0 {
			break
		}
		if blankAfter++; blankAfter == mostBlank {
			after = 0
			break
		}
	}

	if before < 0 && blankBefore == 0 {
		s.penalty++ // start of the file
	}
	if atEnd {
		s.penalty += 21
	}
	blankHere := 0
	if here < 0 {
		blankHere = 1 + blankAfter
	}
	blank := blankBefore + blankHere
	s.penalty += -30*blank + 6*blankHere

	indent := here
	if indent < 0 {
		indent = after
	}
	s.indent += indent
	pick := func(withBlank, without int) int {
		if blank > 0 {
			return withBlank
		}
		return without
	}
	switch {
	case indent < 0 || before < 0 || indent == before:
	case indent > before:
		s.penalty += pick(10, -4)
	case after >= 0 && after > indent:
		s.penalty += pick(17, 24) // like an else between two blocks
	default:
		s.penalty += pick(17, 23) // the end of a block
	}
}
