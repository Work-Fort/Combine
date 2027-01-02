package domain_test

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestRevisionSearchValid(t *testing.T) {
	long := strings.Repeat("a", domain.MaxRevisionQuery)
	for _, q := range []domain.RevisionSearch{
		{Query: " "}, {Query: long}, {Query: ".*["}, {Query: "a", PathPrefix: "docs/"}, {Query: "a", PathPrefix: "docs/re"},
	} {
		if !q.Valid() {
			t.Errorf("%+v is refused", q)
		}
	}
	for _, q := range []domain.RevisionSearch{
		{},
		{Query: long + "a"},
		{Query: "a\nb"},
		{Query: "a\x00"},
		{Query: "\xff"},
		{Query: "a", PathPrefix: "/"},
		{Query: "a", PathPrefix: "/a"},
		{Query: "a", PathPrefix: "a//"},
		{Query: "a", PathPrefix: "../a"},
		{Query: "a", PathPrefix: "a\x00"},
		{Query: "a", PathPrefix: strings.Repeat("a", domain.MaxRevisionPath+1)},
	} {
		if q.Valid() {
			t.Errorf("%.40q in %.40q is allowed", q.Query, q.PathPrefix)
		}
	}
}

func TestRevisionSearchLines(t *testing.T) {
	type found = map[int]string
	for _, c := range []struct {
		query     string
		sensitive bool
		content   string
		skip      int
		want      found
	}{
		{"b", false, "a\nB b\r\n\nb", 0, found{2: "B b", 4: "b"}},
		{"b", true, "a\nB\nb\n", 0, found{3: "b"}},
		{"b", false, "b\nb\nb", 2, found{3: "b"}},
		{"a.c", false, "abc\na.c\n", 0, found{2: "a.c"}},
		{"(?i)x|[", false, "x\n(?I)X|[", 0, found{2: "(?I)X|["}},
		{"ÉCOLE", false, "une école\n", 0, found{1: "une école"}},
		{"ÉCOLE", true, "une école\n", 0, found{}},
		{"kg", false, "5 \u212Ag\n", 0, found{1: "5 \u212Ag"}},
		{"\uFFFD", false, "caf\xe9\n", 0, found{}},
		{"caf", false, "caf\xe9\n", 0, found{1: "caf\uFFFD"}},
		{"ab", false, "a\nb", 0, found{}},
	} {
		got := found{}
		q := domain.RevisionSearch{Query: c.query, CaseSensitive: c.sensitive}
		q.Lines([]byte(c.content), c.skip, func(line int, text string) bool { got[line] = text; return true })
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q in %q after %d: %v, want %v", c.query, c.content, c.skip, got, c.want)
		}
	}
}

// What was found is in the excerpt, wherever it is in a long line.
func TestRevisionSearchExcerpt(t *testing.T) {
	for _, fill := range []string{"x", "é", "日", "\u212A", "😀", "\xff"} {
		for _, before := range []int{0, 1, 127, 128, 129, 5000} {
			for _, after := range []int{0, 1, 600, 5000} {
				line := strings.Repeat(fill, before) + "Needle" + strings.Repeat(fill, after)
				calls := 0
				domain.RevisionSearch{Query: "nEEDLE"}.Lines([]byte(line), 0, func(_ int, text string) bool {
					calls++
					// A byte that isn't UTF-8 is replaced with three.
					if !strings.Contains(text, "Needle") || !utf8.ValidString(text) || fill != "\xff" && (len(text) > domain.MaxRevisionExcerpt || strings.Contains(text, "\uFFFD")) {
						t.Errorf("%d and %d of %q: %q", before, after, fill, text)
					}
					return true
				})
				if calls != 1 {
					t.Errorf("%d and %d of %q: %d matches", before, after, fill, calls)
				}
			}
		}
	}
}
