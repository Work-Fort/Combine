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
