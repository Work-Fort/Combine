package glob

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	old "github.com/gobwas/glob"
)

// These tests compare this package with github.com/gobwas/glob, which it
// replaced, so that stored patterns keep their meaning. The old library is only
// right about some patterns:
//
//   - It can panic, or miss names, if "{...}" is next to something else.
//   - It lets the texts around a "*" overlap, so that "a*a" matches "a", and lets
//     a "?" or "[...]" match nothing. It matches such names although they are
//     shorter than anything that the pattern can stand for.
//   - It mixes up bytes and characters in names that are not ASCII.
//   - With separators, it lets "***" match less than "**".
//
// So it gets patterns without "{...}", one for each combination of alternatives,
// and none of the last three cases.

const comparisons = 60_000

func random(r *rand.Rand, parts []string, most int) string {
	var b strings.Builder
	for range r.IntN(most + 1) {
		b.WriteString(parts[r.IntN(len(parts))])
	}
	return b.String()
}

// randomPattern returns any text of parts of patterns, valid or not.
func randomPattern(r *rand.Rand) string {
	return random(r, []string{
		"a", "b", "ab", "/", ".", "é", "*", "*", "**", "?", "[ab]", "[!a]", "[a-c]", "{a,", "{", "{", ",", ",", "}", "}", "[", "]", "!", "-", `\`,
	}, 8)
}

// randomSeparators returns those of forge rules, or none as in policies.
func randomSeparators(r *rand.Rand) []rune {
	if r.IntN(2) == 0 {
		return []rune{'/'}
	}
	return nil
}

func TestSameSyntaxAsBefore(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	valid := 0
	for range comparisons {
		pattern := randomPattern(r)
		_, err := Compile(pattern)
		_, oldErr := old.Compile(pattern)
		if (err == nil) != (oldErr == nil) {
			t.Fatalf("%q: error %v, before %v", pattern, err, oldErr)
		}
		if err == nil {
			valid++
		}
	}
	if valid < comparisons/4 || valid > comparisons*9/10 {
		t.Errorf("%d of %d patterns are valid", valid, comparisons)
	}
}

func TestSameMatchesAsBefore(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 2))
	matches, compared := 0, 0
	for range comparisons {
		pattern, separators := randomPattern(r), randomSeparators(r)
		nodes, err := Parse(pattern)
		if err != nil {
			continue
		}
		plain := expand(nodes)
		if len(plain) > 50 {
			continue
		}
		g := MustCompile(pattern, separators...)
		for range 4 {
			name := random(r, []string{"a", "b", "ab", "/", ".", ",", "}", "-"}, 5)
			want := slices.ContainsFunc(plain, func(p []Node) bool {
				return len(name) >= minLength(p) && old.MustCompile(plainText(p), separators...).Match(name)
			})
			if got := g.Match(name); got != want {
				t.Fatalf("%q (separators %q) matches %q = %t, before %t", pattern, separators, name, got, want)
			}
			compared++
			if want {
				matches++
			}
		}
	}
	if compared < comparisons || matches < compared/20 {
		t.Errorf("only %d matches in %d comparisons", matches, compared)
	}
}

// TestSamePlainPatternsAsBefore gives the old library the patterns as they are,
// unlike TestSameMatchesAsBefore, which relies on Parse.
func TestSamePlainPatternsAsBefore(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 3))
	compared := 0
	for range comparisons {
		pattern, separators := randomPattern(r), randomSeparators(r)
		nodes, err := Parse(pattern)
		if err != nil || strings.Contains(pattern, "{") || strings.Contains(pattern, "***") {
			continue
		}
		name := random(r, []string{"a", "b", "ab", "/", ".", ",", "}", "-"}, 5)
		if len(name) < minLength(nodes) {
			continue
		}
		if got, want := MustCompile(pattern, separators...).Match(name), old.MustCompile(pattern, separators...).Match(name); got != want {
			t.Fatalf("%q (separators %q) matches %q = %t, before %t", pattern, separators, name, got, want)
		}
		compared++
	}
	if compared < comparisons/20 {
		t.Errorf("only %d comparisons", compared)
	}
}

// expand returns the patterns without alternatives that nodes stand for.
func expand(nodes []Node) [][]Node {
	out := [][]Node{nil}
	for _, n := range nodes {
		next := [][]Node{{n}}
		if n.Kind == AnyOf {
			next = nil
			for _, alternative := range n.Alternatives {
				next = append(next, expand(alternative)...)
			}
		}
		var longer [][]Node
		for _, before := range out {
			for _, after := range next {
				longer = append(longer, slices.Concat(before, after))
			}
		}
		out = longer
	}
	return out
}

// minLength returns the length of the shortest text that nodes, which have no
// alternatives, match.
func minLength(nodes []Node) int {
	length := 0
	for _, n := range nodes {
		switch n.Kind {
		case Text:
			length += len([]rune(n.Text))
		case Single, List, Range:
			length++
		}
	}
	return length
}

// plainText writes nodes, which have no alternatives, as a pattern.
func plainText(nodes []Node) string {
	not := map[bool]string{true: "!"}
	var b strings.Builder
	for i, n := range nodes {
		switch n.Kind {
		case Text:
			b.WriteString(old.QuoteMeta(n.Text))
		case Any, Super:
			// Of stars next to each other, only the strongest counts.
			star := func(n Node) bool { return n.Kind == Any || n.Kind == Super }
			if i > 0 && star(nodes[i-1]) {
				continue
			}
			run := nodes[i:]
			if end := slices.IndexFunc(run, func(n Node) bool { return !star(n) }); end >= 0 {
				run = run[:end]
			}
			if slices.ContainsFunc(run, func(n Node) bool { return n.Kind == Super }) {
				b.WriteString("**")
			} else {
				b.WriteString("*")
			}
		case Single:
			b.WriteString("?")
		case List:
			b.WriteString("[" + not[n.Not])
			if strings.Contains(n.Text, "-") {
				b.WriteString("-") // after anything else it could make a range
			}
			for _, r := range strings.ReplaceAll(n.Text, "-", "") {
				b.WriteString(`\` + string(r))
			}
			b.WriteString("]")
		case Range:
			b.WriteString("[" + not[n.Not] + string(n.Lo) + "-" + string(n.Hi) + "]")
		}
	}
	return b.String()
}
