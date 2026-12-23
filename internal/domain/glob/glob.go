// Package glob matches names, such as those of repositories and branches, with
// glob patterns:
//
//	?        one character that is not a separator
//	*        any text without separators, also none
//	**       any text, also none
//	[abc]    one of these characters
//	[a-z]    one character of this range
//	[!abc]   one character that is none of these, [!a-z] one outside the range
//	{a,b*}   one of these patterns, which may be empty and nested
//	\*       the character after the backslash as itself
//
// Everything else matches itself, and a pattern always matches the whole name.
// Without separators, "*" and "**" are the same. A class is either a list or a
// single range: "-" is itself in "[ab-d]", and "[a-z0-9]" is an error.
//
// This is the syntax of github.com/gobwas/glob, which was used before, with its
// oddities, because stored policies depend on them: a missing "}" at the end is
// added, and a single backslash there is ignored.
package glob

import (
	"fmt"
	"regexp"
	"strings"
)

// Glob is a compiled pattern. It is safe for concurrent use.
type Glob struct {
	re *regexp.Regexp
}

// Compile compiles pattern. "*" and "?" do not match any of separators.
//
// Matching takes time linear in the length of the name, whatever the pattern.
func Compile(pattern string, separators ...rune) (*Glob, error) {
	nodes, err := Parse(pattern)
	if err != nil {
		return nil, err
	}
	single := "."
	if len(separators) > 0 {
		var class strings.Builder
		for _, r := range separators {
			class.WriteString(runeExpr(r))
		}
		single = "[^" + class.String() + "]"
	}
	var b strings.Builder
	b.WriteString(`(?s)\A(?:`)
	writeExpr(&b, nodes, single)
	b.WriteString(`)\z`)
	re, err := regexp.Compile(b.String())
	if err != nil {
		// The parser made a valid expression, so this is about its size. The
		// error would quote the expression, which its author has never seen.
		return nil, errTooComplex
	}
	return &Glob{re: re}, nil
}

// MustCompile is Compile for patterns known to be valid. It panics on others.
func MustCompile(pattern string, separators ...rune) *Glob {
	g, err := Compile(pattern, separators...)
	if err != nil {
		panic(fmt.Sprintf("glob %q: %v", pattern, err))
	}
	return g
}

// Match reports whether g matches all of name.
func (g *Glob) Match(name string) bool {
	return g.re.MatchString(name)
}

// writeExpr writes nodes as a regular expression, in which single matches one
// character that is not a separator.
func writeExpr(b *strings.Builder, nodes []Node, single string) {
	for _, n := range nodes {
		switch n.Kind {
		case Text:
			b.WriteString(regexp.QuoteMeta(n.Text))
		case Any:
			b.WriteString(single + "*")
		case Super:
			b.WriteString(".*")
		case Single:
			b.WriteString(single)
		case List, Range:
			b.WriteString("[")
			if n.Not {
				b.WriteString("^")
			}
			if n.Kind == Range {
				b.WriteString(runeExpr(n.Lo) + "-" + runeExpr(n.Hi))
			}
			for _, r := range n.Text {
				b.WriteString(runeExpr(r))
			}
			b.WriteString("]")
		case AnyOf:
			b.WriteString("(?:")
			for i, alternative := range n.Alternatives {
				if i > 0 {
					b.WriteString("|")
				}
				writeExpr(b, alternative, single)
			}
			b.WriteString(")")
		}
	}
}

// runeExpr returns r as itself in a character class.
func runeExpr(r rune) string {
	return fmt.Sprintf(`\x{%x}`, r)
}
