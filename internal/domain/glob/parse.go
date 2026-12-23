package glob

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Kind is the kind of a Node.
type Kind int

// The kinds of nodes.
const (
	Text   Kind = iota // Text
	Any                // "*"
	Super              // "**"
	Single             // "?"
	List               // one of the characters of Text, or none of them if Not
	Range              // one from Lo to Hi, or outside if Not
	AnyOf              // one of Alternatives
)

// Node is a part of a parsed pattern.
type Node struct {
	Kind         Kind
	Text         string
	Lo, Hi       rune
	Not          bool
	Alternatives [][]Node
}

// maxDepth is how deep alternatives may be nested.
const maxDepth = 100

var (
	errTooComplex = errors.New("the pattern is too complex")
	errOpenClass  = errors.New(`"[" without "]"`)
)

// Parse returns the parts of pattern, which follow each other.
func Parse(pattern string) ([]Node, error) {
	if !utf8.ValidString(pattern) || strings.ContainsAny(pattern, "\x00\uFFFD") {
		return nil, errors.New("the pattern has invalid characters")
	}
	p := parser{rest: []rune(pattern)}
	return p.sequence(0)
}

type parser struct {
	rest []rune
}

// skip drops r if it is next, and reports whether it was.
func (p *parser) skip(r rune) bool {
	if len(p.rest) == 0 || p.rest[0] != r {
		return false
	}
	p.rest = p.rest[1:]
	return true
}

// next drops the next rune, which there must be, and returns it.
func (p *parser) next() rune {
	r := p.rest[0]
	p.rest = p.rest[1:]
	return r
}

// sequence parses up to the end of the pattern or, inside alternatives (depth is
// not 0), up to the end of this one.
func (p *parser) sequence(depth int) ([]Node, error) {
	stop := "?*[{"
	if depth > 0 {
		stop += ",}"
	}
	var out []Node
	for len(p.rest) > 0 {
		switch {
		case depth > 0 && (p.rest[0] == ',' || p.rest[0] == '}'):
			return out, nil
		case p.skip('*'):
			if p.skip('*') {
				out = append(out, Node{Kind: Super})
			} else {
				out = append(out, Node{Kind: Any})
			}
		case p.skip('?'):
			out = append(out, Node{Kind: Single})
		case p.skip('['):
			n, err := p.class()
			if err != nil {
				return nil, err
			}
			out = append(out, n)
		case p.skip('{'):
			if depth == maxDepth {
				return nil, errTooComplex
			}
			n := Node{Kind: AnyOf}
			for more := true; more; more = p.skip(',') {
				alternative, err := p.sequence(depth + 1)
				if err != nil {
					return nil, err
				}
				n.Alternatives = append(n.Alternatives, alternative)
			}
			p.skip('}') // or the pattern ends
			out = append(out, n)
		default:
			if text := p.text(stop); text != "" {
				out = append(out, Node{Kind: Text, Text: text})
			}
		}
	}
	return out, nil
}

// text reads up to the first of the runes in stop without a backslash.
func (p *parser) text(stop string) string {
	var b strings.Builder
	for len(p.rest) > 0 && !strings.ContainsRune(stop, p.rest[0]) {
		if p.skip('\\') && len(p.rest) == 0 {
			break
		}
		b.WriteRune(p.next())
	}
	return b.String()
}

// class parses what follows a "[".
func (p *parser) class() (Node, error) {
	n := Node{Kind: List, Not: p.skip('!')}
	if len(p.rest) > 1 && p.rest[1] == '-' {
		// Any characters can be the ends of a range, also "\" and "]".
		n.Kind, n.Lo = Range, p.next()
		p.next()
		if len(p.rest) == 0 {
			return n, errOpenClass
		}
		if n.Hi = p.next(); n.Hi < n.Lo {
			return n, fmt.Errorf("the range %c-%c is in the wrong order", n.Lo, n.Hi)
		}
		if len(p.rest) > 0 && p.rest[0] != ']' {
			return n, errors.New(`a range must be alone in its "[...]"`)
		}
	} else {
		n.Text = p.text("]")
	}
	if !p.skip(']') {
		return n, errOpenClass
	}
	if n.Kind == List && n.Text == "" {
		return n, errors.New(`"[]" has no characters`)
	}
	return n, nil
}
