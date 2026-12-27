package policy

import (
	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain/glob"
)

// pattern is a compiled repository, branch or scope pattern of a policy.
type pattern struct {
	text    string
	matcher interface{ Match(string) bool }
}

func compilePattern(text string) (*pattern, error) {
	g, err := glob.Compile(text)
	if err != nil {
		return nil, err
	}
	return &pattern{text: text, matcher: g}, nil
}

// scopeSelf stands for the caller's own resource in a shared scope. For a
// repository, own.go says what that is.
const scopeSelf = "self"

// literal reports whether p is the only value that it matches, written without
// anything special in the pattern syntax, escapes included. scopeSelf,
// scopeLead and branchNotDefault are not.
func (p *pattern) literal() bool {
	nodes, err := glob.Parse(p.text)
	return err == nil && !isCallerScope(p.text) && p.text != branchNotDefault &&
		len(nodes) == 1 && nodes[0].Kind == glob.Text && nodes[0].Text == p.text
}

// everything reports whether p is "*", which does not limit anything. Other
// patterns are limits, even if they happen to match every name.
func (p *pattern) everything() bool { return p.text == "*" }

// Match reports whether p matches name. If the matcher panics, which would be a
// bug in it, p matches nothing: its rule grants nothing, and the other requests
// go on.
func (p *pattern) Match(name string) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("policy pattern failed, so it matches nothing", "pattern", p.text, "name", name, "panic", r)
			ok = false
		}
	}()
	return p.matcher.Match(name)
}
