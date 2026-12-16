// Package cilog cuts CI job logs down to what explains a failure: the lines
// of the failed steps around the failing lines, without ANSI codes and
// timestamps.
package cilog

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// ContextLines is how many lines around a failing line are kept.
	ContextLines = 15
	// MaxBytes caps a cut log.
	MaxBytes = 64 << 10
	// MaxExcerptLines caps an excerpt.
	MaxExcerptLines = 40
	// maxExcerptLineLen caps each excerpt line, in runes.
	maxExcerptLineLen = 300
	// tailLines are kept when no line looks like a failure.
	tailLines = 2 * ContextLines

	// Gap separates the kept parts of a log.
	Gap = "..."
	// TruncatedMarker ends a log cut to MaxBytes.
	TruncatedMarker = "[log truncated by Combine]"
)

var (
	ansi      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)
	timestamp = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z) ?`)
	errorWord = regexp.MustCompile(`(?i)error`)
)

// Line is one cleaned log line.
type Line struct {
	Text string
	// Time is the line's timestamp, or that of the last line before it that
	// had one; zero if none had.
	Time time.Time
}

// Clean strips ANSI escape codes, a leading timestamp and trailing white
// space from line.
func Clean(line string) string {
	line = timestamp.ReplaceAllString(line, "")
	return strings.TrimRight(ansi.ReplaceAllString(line, ""), " \t\r")
}

// Parse splits raw into cleaned lines.
func Parse(raw []byte) []Line {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	raw = bytes.TrimSuffix(raw, []byte("\n"))
	if len(raw) == 0 {
		return nil
	}
	parts := strings.Split(string(raw), "\n")
	lines := make([]Line, 0, len(parts))
	var last time.Time
	for _, p := range parts {
		p = strings.TrimSuffix(p, "\r")
		if m := timestamp.FindStringSubmatch(p); m != nil {
			if t, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
				last = t
			}
		}
		lines = append(lines, Line{Text: Clean(p), Time: last})
	}
	return lines
}

// severity ranks how strongly a line points at a failure; 0 is not at all.
func severity(text string) int {
	switch {
	case strings.Contains(text, "--- FAIL"), strings.Contains(text, "panic"),
		strings.Contains(text, "DATA RACE"), strings.Contains(text, "##[error]"):
		return 3
	case strings.Contains(text, "FAIL"):
		return 2
	case errorWord.MatchString(text):
		return 1
	}
	return 0
}

// FailedStepLines returns the lines logged while a failed step ran, by the
// steps' start and end times (to the second, inclusive). It returns all lines
// when no step failed, the steps have no times, or no line falls in them.
func FailedStepLines(lines []Line, steps []domain.ForgeJobStep) []Line {
	type window struct{ from, to time.Time }
	var windows []window
	for _, s := range steps {
		if s.Failed() && s.StartedAt != nil && s.CompletedAt != nil {
			windows = append(windows, window{s.StartedAt.Truncate(time.Second), s.CompletedAt.Truncate(time.Second)})
		}
	}
	if len(windows) == 0 {
		return lines
	}
	var out []Line
	for _, l := range lines {
		if l.Time.IsZero() {
			continue
		}
		t := l.Time.Truncate(time.Second)
		for _, w := range windows {
			if !t.Before(w.from) && !t.After(w.to) {
				out = append(out, l)
				break
			}
		}
	}
	if len(out) == 0 {
		return lines
	}
	return out
}

// Result is a cut log.
type Result struct {
	Text      string
	Truncated bool
}

// Cut keeps the lines around the failing lines (ContextLines either side),
// separating the kept parts with Gap, or the last lines when none fails.
// Logs longer than MaxBytes are cut there and end with TruncatedMarker.
func Cut(lines []Line) Result {
	keep := make([]bool, len(lines))
	matched := false
	for i, l := range lines {
		if severity(l.Text) > 0 {
			matched = true
			for j := max(0, i-ContextLines); j <= min(len(lines)-1, i+ContextLines); j++ {
				keep[j] = true
			}
		}
	}
	if !matched {
		for j := max(0, len(lines)-tailLines); j < len(lines); j++ {
			keep[j] = true
		}
	}
	var b strings.Builder
	var res Result
	write := func(s string) bool {
		if b.Len()+len(s)+1 > MaxBytes-len(TruncatedMarker)-1 {
			res.Truncated = true
			return false
		}
		b.WriteString(s)
		b.WriteByte('\n')
		return true
	}
	prev := -1
	for i, l := range lines {
		if !keep[i] {
			continue
		}
		if prev >= 0 && i != prev+1 || prev < 0 && i > 0 {
			if !write(Gap) {
				break
			}
		}
		if !write(l.Text) {
			break
		}
		prev = i
	}
	if prev >= 0 && prev < len(lines)-1 && !res.Truncated {
		write(Gap)
	}
	if res.Truncated {
		b.WriteString(TruncatedMarker)
		b.WriteByte('\n')
	}
	res.Text = b.String()
	return res
}

// Excerpt picks at most MaxExcerptLines lines that best explain a failure:
// the strongest failing lines first (Go test failures, panics, races, step
// errors, then FAIL and error lines), each with the two lines after it if it
// is among the strongest. The lines keep their order in the log. Without
// failing lines, it is the end of the log.
func Excerpt(lines []Line) []string {
	pick := make([]bool, len(lines))
	picked := 0
	add := func(i int) {
		if i < len(lines) && !pick[i] && picked < MaxExcerptLines && strings.TrimSpace(lines[i].Text) != "" {
			pick[i] = true
			picked++
		}
	}
	for level := 3; level >= 1; level-- {
		for i, l := range lines {
			if severity(l.Text) != level {
				continue
			}
			add(i)
			if level == 3 {
				add(i + 1)
				add(i + 2)
			}
		}
	}
	if picked == 0 {
		for i := max(0, len(lines)-MaxExcerptLines); i < len(lines); i++ {
			add(i)
		}
	}
	out := make([]string, 0, picked)
	for i, l := range lines {
		if pick[i] {
			out = append(out, shorten(l.Text))
		}
	}
	return out
}

func shorten(s string) string {
	if utf8.RuneCountInString(s) <= maxExcerptLineLen {
		return s
	}
	r := []rune(s)
	return fmt.Sprintf("%s…", string(r[:maxExcerptLineLen]))
}
