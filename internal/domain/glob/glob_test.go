package glob

import (
	"strings"
	"testing"
	"time"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern  string
		yes, not []string
	}{
		{"", []string{""}, []string{"a"}},
		{"main", []string{"main"}, []string{"", "mai", "main2", "xmain", "main\n"}},
		{"*", []string{"", "a", "a/b", "a\nb", "\xff"}, nil},
		{"**", []string{"", "a", "a/b"}, nil},
		{"release/*", []string{"release/", "release/v1/x"}, []string{"release", "xrelease/"}},
		{"?", []string{"a", "/", "é", "\xff", "\n"}, []string{"", "ab"}},
		{"[ab-d]", []string{"a", "b", "-", "d"}, []string{"c", "", "ab"}},
		{"[a-c]", []string{"a", "b", "c"}, []string{"-", "d"}},
		{"[!a-c]", []string{"-", "d", "é", "\xff"}, []string{"a", ""}},
		{"[!ab]", []string{"c", "!"}, []string{"a", "b", ""}},
		{"[!!-#]", []string{"$"}, []string{"!", "\"", "#"}},
		{"[^a]", []string{"^", "a"}, []string{"b"}},
		{`[\]a]`, []string{"]", "a"}, []string{`\`}},
		{"[]-a]", []string{"]", "^", "a"}, []string{"b"}},
		{`[\-a]`, []string{`\`, "]", "a"}, []string{"-"}},
		{"{a,b*}c", []string{"ac", "bc", "bxc"}, []string{"a", "c", "axc"}},
		{"a{b,{c,d}e,}", []string{"a", "ab", "ace", "ade"}, []string{"ac", "abe"}},
		{"{}", []string{""}, []string{"a"}},
		{"{a,b", []string{"a", "b"}, []string{"{a", "{a,b"}},
		{`{a\,b,\}}`, []string{"a,b", "}"}, []string{"a", "b"}},
		{"a,b}]", []string{"a,b}]"}, nil},
		{`\*\?\[\{\\`, []string{`*?[{\`}, nil},
		{`\a`, []string{"a"}, []string{`\a`}},
		{`a\`, []string{"a"}, []string{`a\`}},
		{"a.+(b)|^$", []string{"a.+(b)|^$"}, []string{"aa"}},

		// The library that was used before got these wrong, or panicked.
		{"*a{,}", []string{"a", "ba"}, []string{"", "ab"}},
		{"-{,}", []string{"-"}, []string{""}},
		{"{,}b", []string{"b"}, []string{"", "ab"}},
		{"{?*,?}", []string{"-", "ab"}, []string{""}},
		{"{*,b}x", []string{"x", "bx", "aax"}, []string{"b"}},
		{"{*b,b}", []string{"b", "bb", "ab"}, []string{"a"}},
		{"{?,ab}c", []string{"xc", "abc"}, []string{"c"}},
		{"ab*ab", []string{"abab", "abxab"}, []string{"ab"}},
		{"a*a", []string{"aa", "aba"}, []string{"a"}},
		{"?b", []string{"éb"}, []string{"b"}},
	} {
		g, err := Compile(c.pattern)
		if err != nil {
			t.Errorf("%q: %v", c.pattern, err)
			continue
		}
		for _, name := range c.yes {
			if !g.Match(name) {
				t.Errorf("%q does not match %q", c.pattern, name)
			}
		}
		for _, name := range c.not {
			if g.Match(name) {
				t.Errorf("%q matches %q", c.pattern, name)
			}
		}
	}
}

func TestSeparators(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"feat/*", "feat/a", true},
		{"feat/*", "feat/a/b", false},
		{"feat/**", "feat/a/b", true},
		{"feat/***", "feat/a/b", true},
		{"feat?a", "feat/a", false},
		{"feat[/]a", "feat/a", true},
		{"feat[!x]a", "feat/a", true},
		{"{feat,fix}/*", "fix/a", true},
		{"{*,x/*}", "x/y", true},
		{"{*,x/*}", "y/y", false},
	} {
		if got := MustCompile(c.pattern, '/').Match(c.name); got != c.want {
			t.Errorf("%q matches %q = %t", c.pattern, c.name, got)
		}
	}
	// Separators that mean something in a character class.
	if g := MustCompile("a*", ']', '^', '-', '\\'); !g.Match("ab") || g.Match("a]") || g.Match("a^") || g.Match("a-") || g.Match(`a\`) {
		t.Error("special separators do not separate")
	}
}

func TestInvalid(t *testing.T) {
	for _, pattern := range []string{
		"[", "[]", "[!]", "[a", "[a-", "[a-c", "[c-a]", "[a-]]", "[a-z0-9]", `[a\]`, "{a,[b}",
		"a\xff", "a\uFFFD", "a\x00b", strings.Repeat("{", maxDepth+1),
	} {
		if _, err := Compile(pattern); err == nil {
			t.Errorf("%q compiles", pattern)
		}
	}
}

// TestHardPatterns checks patterns that are slow in matchers that try one way
// after the other.
func TestHardPatterns(t *testing.T) {
	name := strings.Repeat("a", 2000)
	start := time.Now()
	for _, pattern := range []string{
		strings.Repeat("*a", 50) + "b",
		strings.Repeat("{a,*}", 50) + "b",
		strings.Repeat("{,}", 1000) + "b",
		strings.Repeat("{", maxDepth) + "b",
	} {
		if MustCompile(pattern).Match(name) {
			t.Errorf("%.20q matches", pattern)
		}
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %v", took)
	}
}
