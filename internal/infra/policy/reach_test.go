package policy

import (
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain/glob"
)

// TestReachedBy also checks each answer with the compiled pattern: a pattern
// reaches a kind of target exactly if it matches the example.
func TestReachedBy(t *testing.T) {
	const none = ""
	for _, c := range []struct{ pattern, repo, app string }{
		{"*", "x", "bundle:p/a"},
		{"**", "x", "bundle:p/a"},
		{"b*", "b", "bundle:p/a"},
		{"bundle*", "bundle", "bundle:p/a"},
		{"bundle:*", none, "bundle:p/a"},
		{"bundle:prj_1/*", none, "bundle:prj_1/a"},
		{"bundle:prj_1/a", none, "bundle:prj_1/a"},
		{"bundle:prj_1", none, none},
		{"bundle:prj_1/", none, none},
		{"bundle:/a", none, none},
		{"bundle:p/a/b", none, none},
		{"bundle:-p/*", none, none},
		{"bundles*", "bundles", none},
		{"[b]undle:*", none, "bundle:p/a"},
		{"[!b]undle:*", none, none},
		{"[!b]*", "x", none},
		{"[a-c]*", "a", "bundle:p/a"},
		{"[!a-c]*", "x", none},
		{"[é]*", "é", none},
		{"[:]*", none, none},
		{"?undle?p/a", "bundle-p/a", "bundle:p/a"},
		{"{flow,bundle:p/*}", "flow", "bundle:p/a"},
		{"{b,c}{undle,}:{p,q}/a", none, "bundle:p/a"},
		{"*-api", "x-api", "bundle:p/x-api"},
		{"*/a", "x/a", "bundle:p/a"},
		{"*:*:*", none, none},
		{`bundle\:p/\*`, none, none},
		{"flow", "flow", none},
		{"é*", "é", none},
		{"*b{,}", "b", "bundle:p/b"},
		{"x{*,y}z", "xz", none},
		{"[a", none, none},
	} {
		for _, k := range []struct {
			name    string
			kind    targetKind
			example string
		}{{"repositories", repoTargets, c.repo}, {"apps", bundleTargets, c.app}} {
			if got, want := k.kind.reachedBy(c.pattern), k.example != none; got != want {
				t.Errorf("%q reaches %s = %t, want %t", c.pattern, k.name, got, want)
			}
			if k.example != none && !glob.MustCompile(c.pattern).Match(k.example) {
				t.Errorf("%q does not match the example %q", c.pattern, k.example)
			}
		}
	}
}

func TestWebAppPattern(t *testing.T) {
	apps := []string{"p/a", "p/b", "prj_1/a", "prj_1/x-api", "prj_2/a", "u/a", "x/undle", "b/bundle", "p/a-b", "p/a.b", "q/e"}
	for pattern, want := range map[string]string{
		"*":                          "*",
		"**":                         "**",
		"b*":                         "*",
		"bundle*":                    "*",
		"bundle:*":                   "*",
		"*:*":                        "*",
		"bundle:p/a":                 "p/a",
		"*/a":                        "*/a",
		"*u*":                        "*",
		"*a":                         "*a",
		"{flow,bundle:prj_2/*}":      "prj_2/*",
		"{bundle:p,bundle:prj_1}/a":  "{p/a,prj_1/a}",
		"{b,c}{undle,}:{p,q}/[!b-d]": "{p,q}/[!b-d]",
		"?undle?p/?":                 "p/?",
		"[a-c]undle[:]p/[ab]*":       "p/[ab]*",
		"[!f]*/a":                    "*/a",
		"{bundle:p/*,*/a}":           "{*/a,p/*}",
		"{b*,bundle:p/a}":            "*",
		`bundle:p/a[\b-]b`:           "p/a[-b]b",
		`{x\,,bundle:}p/a`:           "p/a",
		"prj_1/*":                    "",
		"flow":                       "",
		"bundles*":                   "",
		"bundle:prj_1":               "",
		"[!b]*":                      "",
		"[a":                         "",
	} {
		got := webAppPattern(pattern)
		if got != want {
			t.Errorf("%q: web apps %q, want %q", pattern, got, want)
		}
		if pattern == "[a" {
			continue
		}
		whole := glob.MustCompile(pattern)
		for _, app := range apps {
			match := got != "" && glob.MustCompile(got).Match(app)
			if match != whole.Match(bundleTargetPrefix+app) {
				t.Errorf("%q as %q matches %s = %t", pattern, got, app, match)
			}
		}
	}
	// Alternatives do not multiply.
	if got := webAppPattern(strings.Repeat("{,}", 40) + "b*"); got != "*" {
		t.Errorf("many alternatives: %q", got)
	}
}
