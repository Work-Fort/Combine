package policy

import (
	"strings"

	"github.com/gobwas/glob/syntax"
	"github.com/gobwas/glob/syntax/ast"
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
	tree, err := syntax.Parse(pattern)
	if err != nil {
		return false
	}
	return k.after(tree, 1)&(1<<k.accept) != 0
}

// after returns the states that k can be in after text that n matches, from any
// of the states in from.
func (k targetKind) after(n *ast.Node, from stateSet) stateSet {
	switch n.Kind {
	case ast.KindPattern:
		for _, c := range n.Children {
			from = k.after(c, from)
		}
		return from
	case ast.KindAnyOf:
		var out stateSet
		for _, c := range n.Children {
			out |= k.after(c, from)
		}
		return out
	case ast.KindText:
		for _, r := range n.Value.(ast.Text).Text {
			from = k.step(from, string(r), nil)
		}
		return from
	case ast.KindAny, ast.KindSuper: // the same without separators
		for {
			more := from | k.step(from, k.runes, nil)
			if more == from {
				return from
			}
			from = more
		}
	case ast.KindSingle:
		return k.step(from, k.runes, nil)
	case ast.KindList:
		l := n.Value.(ast.List)
		return k.step(from, k.runes+l.Chars, func(r rune) bool { return strings.ContainsRune(l.Chars, r) != l.Not })
	case ast.KindRange:
		l := n.Value.(ast.Range)
		return k.step(from, k.runes+string(l.Lo)+string(l.Hi), func(r rune) bool { return (l.Lo <= r && r <= l.Hi) != l.Not })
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
