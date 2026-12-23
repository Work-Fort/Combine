package policy

import (
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain/glob"
)

// This file decides whether a pattern matches any target at all, for the
// "anywhere" questions of eval. A rule's repo pattern is matched against
// repository names and against BundleTargets, so its text alone does not tell
// which of them it reaches: "b*" reaches both.

// targetKind describes a kind of target as a small state machine, which starts
// in state 0. next returns the state after r, or false if no target goes on so.
type targetKind struct {
	next   func(state int, r rune) (int, bool)
	accept int
	// runes has one of every sort of rune that next tells apart.
	runes string
}

// stateSet is a set of the states of a targetKind, one bit each.
type stateSet uint32

const idAlnum = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// repoTargets are repository names: any text without a colon.
var repoTargets = targetKind{
	next:   func(_ int, r rune) (int, bool) { return 1, r != ':' },
	accept: 1,
	runes:  idAlnum + "._-/",
}

// bundleTargets are BundleTargets of IDs as web bundles have them: letters,
// digits, dots, dashes and underscores, with a letter or digit first.
var bundleTargets = func() targetKind {
	const (
		projectStart = len(bundleTargetPrefix) + iota
		project
		appStart
		app
	)
	return targetKind{
		next: func(state int, r rune) (int, bool) {
			if state < projectStart {
				return state + 1, r == rune(bundleTargetPrefix[state])
			}
			alnum := strings.ContainsRune(idAlnum, r)
			switch state {
			case projectStart, appStart:
				return state + 1, alnum
			case project:
				if r == '/' {
					return appStart, true
				}
			}
			return state, alnum || strings.ContainsRune("._-", r)
		},
		accept: app,
		runes:  idAlnum + "._-/:",
	}
}()

// reachedBy reports whether pattern matches any target of kind k. An invalid
// pattern matches none.
func (k targetKind) reachedBy(pattern string) bool {
	nodes, err := glob.Parse(pattern)
	if err != nil {
		return false
	}
	return k.afterAll(nodes, 1)&(1<<k.accept) != 0
}

// afterAll returns the states that k can be in after text that nodes, which
// follow each other, match, from any of the states in from.
func (k targetKind) afterAll(nodes []glob.Node, from stateSet) stateSet {
	for _, n := range nodes {
		from = k.after(n, from)
	}
	return from
}

// after is afterAll for a single node.
func (k targetKind) after(n glob.Node, from stateSet) stateSet {
	switch n.Kind {
	case glob.AnyOf:
		var out stateSet
		for _, alternative := range n.Alternatives {
			out |= k.afterAll(alternative, from)
		}
		return out
	case glob.Text:
		for _, r := range n.Text {
			from = k.step(from, string(r), nil)
		}
		return from
	case glob.Any, glob.Super: // the same without separators
		for {
			more := from | k.step(from, k.runes, nil)
			if more == from {
				return from
			}
			from = more
		}
	case glob.Single:
		return k.step(from, k.runes, nil)
	case glob.List:
		return k.step(from, k.runes+n.Text, func(r rune) bool { return strings.ContainsRune(n.Text, r) != n.Not })
	case glob.Range:
		return k.step(from, k.runes+string(n.Lo)+string(n.Hi), func(r rune) bool { return (n.Lo <= r && r <= n.Hi) != n.Not })
	}
	return 0
}

// step returns the states after one of runes that match allows, or any of them
// if match is nil.
func (k targetKind) step(from stateSet, runes string, match func(rune) bool) stateSet {
	var out stateSet
	for _, r := range runes {
		if match != nil && !match(r) {
			continue
		}
		for state := 0; from>>state != 0; state++ {
			if from&(1<<state) == 0 {
				continue
			}
			if to, ok := k.next(state, r); ok {
				out |= 1 << to
			}
		}
	}
	return out
}

// webAppPattern returns the "bundle" scope pattern for the web apps that the repo
// pattern matches: "*" for "b*", and "prj_2/*" for "{flow,bundle:prj_2/*}". It
// is empty if pattern matches none.
func webAppPattern(pattern string) string {
	nodes, err := glob.Parse(pattern)
	if err != nil {
		return ""
	}
	tails := slices.DeleteFunc(appTails(nodes, 1), func(tail string) bool {
		return !bundleTargets.reachedBy(bundleTargetPrefix + tail)
	})
	slices.Sort(tails)
	switch tails = slices.Compact(tails); {
	case len(tails) == 0:
		return ""
	case len(tails) == 1:
		return tails[0]
	case slices.Contains(tails, "*"):
		return "*"
	}
	return "{" + strings.Join(tails, ",") + "}"
}

// appTails returns patterns for what nodes, which follow each other, can still
// match after the end of bundleTargetPrefix, for every way in which that end is
// inside one of them or right after it. from has the states of bundleTargets
// before them, all within the prefix.
func appTails(nodes []glob.Node, from stateSet) []string {
	const within = stateSet(1)<<len(bundleTargetPrefix) - 1
	var out []string
	for i, n := range nodes {
		rest := patternText(nodes[i+1:])
		for _, tail := range nodeTails(n, from) {
			out = append(out, tail+rest)
		}
		from = bundleTargets.after(n, from) & within
	}
	return out
}

// nodeTails is appTails for a single node.
func nodeTails(n glob.Node, from stateSet) []string {
	const end = len(bundleTargetPrefix)
	var out []string
	switch n.Kind {
	case glob.AnyOf:
		for _, alternative := range n.Alternatives {
			out = append(out, appTails(alternative, from)...)
		}
	case glob.Text:
		for state := range end {
			if from&(1<<state) == 0 {
				continue
			}
			if tail, ok := strings.CutPrefix(n.Text, bundleTargetPrefix[state:]); ok {
				out = append(out, textEscaper.Replace(tail))
			}
		}
	case glob.Any, glob.Super:
		if from != 0 {
			out = append(out, patternText([]glob.Node{n}))
		}
	default: // one rune
		if bundleTargets.after(n, from)&(1<<end) != 0 {
			out = append(out, "")
		}
	}
	return out
}

var (
	textEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`, "{", `\{`, "}", `\}`, ",", `\,`)
	listEscaper = strings.NewReplacer(`\`, `\\`, "]", `\]`, "!", `\!`)
)

// patternText writes nodes, which follow each other, as a pattern.
func patternText(nodes []glob.Node) string {
	not := map[bool]string{true: "!"}
	var b strings.Builder
	for _, n := range nodes {
		switch n.Kind {
		case glob.AnyOf:
			alternatives := make([]string, 0, len(n.Alternatives))
			for _, alternative := range n.Alternatives {
				alternatives = append(alternatives, patternText(alternative))
			}
			b.WriteString("{" + strings.Join(alternatives, ",") + "}")
		case glob.Text:
			b.WriteString(textEscaper.Replace(n.Text))
		case glob.Any:
			b.WriteString("*")
		case glob.Super:
			b.WriteString("**")
		case glob.Single:
			b.WriteString("?")
		case glob.List:
			chars := n.Text
			if strings.Contains(chars, "-") {
				// Anywhere but first it could make a range.
				chars = "-" + strings.ReplaceAll(chars, "-", "")
			}
			b.WriteString("[" + not[n.Not] + listEscaper.Replace(chars) + "]")
		case glob.Range:
			b.WriteString("[" + not[n.Not] + string(n.Lo) + "-" + string(n.Hi) + "]")
		}
	}
	return b.String()
}
