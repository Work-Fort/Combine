package cilog

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func ts(sec int) string {
	return time.Date(2026, 12, 16, 10, 0, sec, 1234567, time.UTC).Format("2006-01-02T15:04:05.0000000Z")
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-16T10:00:00.1234567Z \x1b[31;1mError:\x1b[0m boom  ": "Error: boom",
		"\x1b]0;title\x07plain":                     "plain",
		"no timestamp 2026-12-16T10:00:00Z inside":  "no timestamp 2026-12-16T10:00:00Z inside",
		"2026-12-16T10:00:00Z ##[group]Run go test": "##[group]Run go test",
		"line\r": "line",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseInheritsTimes(t *testing.T) {
	lines := Parse([]byte("\xef\xbb\xbf" + ts(1) + " a\ncontinued\n" + ts(3) + " b\n"))
	if len(lines) != 3 || lines[0].Text != "a" || lines[1].Text != "continued" || lines[2].Text != "b" {
		t.Fatalf("lines = %+v", lines)
	}
	if !lines[1].Time.Equal(lines[0].Time) || lines[2].Time.Second() != 3 {
		t.Errorf("times = %v %v %v", lines[0].Time, lines[1].Time, lines[2].Time)
	}
}

func step(n int, conclusion string, from, to int) domain.ForgeJobStep {
	start := time.Date(2026, 12, 16, 10, 0, from, 0, time.UTC)
	end := time.Date(2026, 12, 16, 10, 0, to, 0, time.UTC)
	return domain.ForgeJobStep{Number: n, Name: fmt.Sprint("step", n), Conclusion: conclusion, StartedAt: &start, CompletedAt: &end}
}

func TestFailedStepLines(t *testing.T) {
	var raw strings.Builder
	for sec := range 10 {
		fmt.Fprintf(&raw, "%s line %d\n", ts(sec), sec)
	}
	lines := Parse([]byte(raw.String()))
	// Step 2 failed from second 3 to 5; the failure's last line shares its
	// second with the next step and is kept.
	got := FailedStepLines(lines, []domain.ForgeJobStep{step(1, "success", 0, 3), step(2, "failure", 3, 5), step(3, "success", 5, 9)})
	var texts []string
	for _, l := range got {
		texts = append(texts, l.Text)
	}
	if strings.Join(texts, ",") != "line 3,line 4,line 5" {
		t.Errorf("failed step lines = %v", texts)
	}
	if got := FailedStepLines(lines, []domain.ForgeJobStep{step(1, "success", 0, 9)}); len(got) != len(lines) {
		t.Errorf("no failed step kept %d lines, want all", len(got))
	}
	if got := FailedStepLines(lines, []domain.ForgeJobStep{{Number: 1, Conclusion: "failure"}}); len(got) != len(lines) {
		t.Errorf("steps without times kept %d lines, want all", len(got))
	}
	if got := FailedStepLines(lines, []domain.ForgeJobStep{step(1, "failure", 40, 50)}); len(got) != len(lines) {
		t.Errorf("empty failed step window kept %d lines, want all", len(got))
	}
}

func numbered(n int, special map[int]string) []Line {
	lines := make([]Line, n)
	for i := range lines {
		lines[i].Text = fmt.Sprintf("ok %d", i)
		if s, ok := special[i]; ok {
			lines[i].Text = s
		}
	}
	return lines
}

func TestCutContext(t *testing.T) {
	lines := numbered(200, map[int]string{50: "--- FAIL: TestX", 60: "    x_test.go:3: Error: want 1", 150: "panic: boom"})
	res := Cut(lines)
	if res.Truncated {
		t.Error("truncated")
	}
	got := strings.Split(strings.TrimSuffix(res.Text, "\n"), "\n")
	// Lines 35..75 and 135..165, with gaps before, between and after.
	want := []string{Gap}
	for i := 35; i <= 75; i++ {
		want = append(want, lines[i].Text)
	}
	want = append(want, Gap)
	for i := 135; i <= 165; i++ {
		want = append(want, lines[i].Text)
	}
	want = append(want, Gap)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("cut =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestCutMatches(t *testing.T) {
	for _, text := range []string{"--- FAIL: TestA", "FAIL\tpkg", "panic: x", "WARNING: DATA RACE", "some ERROR here", "##[error]Process completed with exit code 1."} {
		res := Cut(numbered(100, map[int]string{0: text}))
		if !strings.HasPrefix(res.Text, text+"\n") || strings.Contains(res.Text, "ok 16\n") {
			t.Errorf("%q not matched: %q", text, res.Text[:min(80, len(res.Text))])
		}
	}
	// Without failing lines, the end of the log.
	res := Cut(numbered(100, nil))
	if !strings.HasPrefix(res.Text, Gap+"\nok 70\n") || !strings.HasSuffix(res.Text, "ok 99\n") {
		t.Errorf("tail = %q", res.Text)
	}
	if res := Cut(nil); res.Text != "" || res.Truncated {
		t.Errorf("empty = %+v", res)
	}
}

func TestCutCap(t *testing.T) {
	long := strings.Repeat("y", 1000)
	special := map[int]string{}
	for i := 0; i < 400; i++ {
		special[i] = "error " + long
	}
	res := Cut(numbered(400, special))
	if !res.Truncated || len(res.Text) > MaxBytes || !strings.HasSuffix(res.Text, TruncatedMarker+"\n") {
		t.Errorf("cap: truncated=%v len=%d tail=%q", res.Truncated, len(res.Text), res.Text[len(res.Text)-40:])
	}
	if !strings.HasPrefix(res.Text, "error ") {
		t.Errorf("cap keeps the first failures, got %q", res.Text[:20])
	}
}

func TestExcerpt(t *testing.T) {
	special := map[int]string{
		5:  "compile error in foo",
		10: "--- FAIL: TestA (0.00s)",
		11: "    a_test.go:9: got 1, want 2",
		12: "",
		13: "    still TestA",
		80: "FAIL\tgithub.com/x/y\t0.1s",
	}
	got := Excerpt(numbered(100, special))
	want := []string{"compile error in foo", "--- FAIL: TestA (0.00s)", "    a_test.go:9: got 1, want 2", "FAIL\tgithub.com/x/y\t0.1s"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("excerpt = %q, want %q", got, want)
	}

	// At most MaxExcerptLines, strongest first.
	many := map[int]string{}
	for i := range 100 {
		many[i] = fmt.Sprintf("error %d", i)
	}
	many[99] = "panic: late " + strings.Repeat("z", 500)
	got = Excerpt(numbered(100, many))
	if len(got) != MaxExcerptLines || !strings.HasPrefix(got[len(got)-1], "panic: late") || !strings.HasSuffix(got[len(got)-1], "…") {
		t.Errorf("excerpt of many = %d lines, last %q", len(got), got[len(got)-1][:20])
	}
	if got := Excerpt(numbered(100, nil)); len(got) != MaxExcerptLines || got[0] != "ok 60" {
		t.Errorf("excerpt without failures = %v", got)
	}
}
