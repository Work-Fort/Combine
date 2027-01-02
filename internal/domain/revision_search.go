package domain

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxRevisionQuery bounds the text of a search, in bytes.
	MaxRevisionQuery = 256
	// MaxRevisionExcerpt bounds what a match has of its line, in bytes.
	MaxRevisionExcerpt = 512
	// excerptLead is how much of a long line comes before the text that was found.
	excerptLead = 128
)

// RevisionSearch is what to look for in the files of a commit.
type RevisionSearch struct {
	// Query is literal text within one line, never a pattern.
	Query string
	// PathPrefix is what the paths of the files start with, byte by byte: "doc" includes
	// docs/a and doc.go, and "docs/" only what is in that directory. It may be empty.
	PathPrefix string
	// CaseSensitive is whether upper and lower case differ.
	CaseSensitive bool
}

// Valid reports whether the search can be done.
func (q RevisionSearch) Valid() bool {
	if q.Query == "" || len(q.Query) > MaxRevisionQuery || !utf8.ValidString(q.Query) || strings.ContainsAny(q.Query, "\n\x00") {
		return false
	}
	return q.PathPrefix == "" || len(q.PathPrefix) <= MaxRevisionPath && ValidRevisionPath([]byte(strings.TrimSuffix(q.PathPrefix, "/")))
}

// HasFile reports whether the file at path is one to search.
func (q RevisionSearch) HasFile(path string) bool { return strings.HasPrefix(path, q.PathPrefix) }

// HasFilesIn reports whether files to search can be below the directory dir.
func (q RevisionSearch) HasFilesIn(dir string) bool {
	dir += "/"
	return strings.HasPrefix(dir, q.PathPrefix) || strings.HasPrefix(q.PathPrefix, dir)
}

// RevisionCursor is a place in a search, which goes through the files in the order of the
// Git trees. The zero value is the start.
type RevisionCursor struct {
	// Path is the last file or directory that was searched.
	Path string
	// Line is the last line that was searched, if it wasn't all of a file, or else 0.
	Line int
}

// RevisionMatch is a line with the text. Its path is the bytes that Git has.
type RevisionMatch struct {
	Path string
	// Line counts from 1.
	Line int
	// Text is the line without its end, or a part of a long one. It is valid UTF-8.
	Text string
}

// RevisionSearchPage is a part of the matches.
type RevisionSearchPage struct {
	Matches []RevisionMatch
	// Next is where to go on, or nil if that isn't possible or nothing is left.
	Next *RevisionCursor
	// Truncated is set if a limit ended the page or left out a file.
	Truncated bool
}

// Lines calls found for each line of content after the first skip that has the text, until
// it returns false.
func (q RevisionSearch) Lines(content []byte, skip int, found func(line int, text string) bool) {
	want := []byte(q.Query)
	if !q.CaseSensitive {
		want = foldCase(nil, want)
	}
	var folded []byte
	number := 0
	for line := range bytes.SplitSeq(content, []byte("\n")) {
		number++
		if number <= skip {
			continue
		}
		in := line
		if !q.CaseSensitive {
			folded = foldCase(folded[:0], line)
			in = folded
		}
		at := bytes.Index(in, want)
		if at < 0 {
			continue
		}
		if !q.CaseSensitive {
			at = unfoldedOffset(line, at)
		}
		if !found(number, excerpt(line, at)) {
			return
		}
	}
}

// foldCase appends text to dst with one form for all cases of a letter. It takes linear
// time for any query, unlike a regular expression. Bytes that aren't UTF-8 stay.
func foldCase(dst, text []byte) []byte {
	for len(text) > 0 {
		if c := text[0]; c < utf8.RuneSelf {
			if 'a' <= c && c <= 'z' {
				c -= 'a' - 'A'
			}
			dst, text = append(dst, c), text[1:]
			continue
		}
		r, n := utf8.DecodeRune(text)
		if r == utf8.RuneError && n == 1 {
			dst = append(dst, text[0])
		} else {
			dst = utf8.AppendRune(dst, foldRune(r))
		}
		text = text[n:]
	}
	return dst
}

// foldRune returns the smallest of the characters that only differ in case. For ASCII
// letters, that is the capital one.
func foldRune(r rune) rune {
	smallest := r
	for other := unicode.SimpleFold(r); other != r; other = unicode.SimpleFold(other) {
		smallest = min(smallest, other)
	}
	return smallest
}

// unfoldedOffset returns where in text the byte at of its folded form comes from. The two
// can have different lengths.
func unfoldedOffset(text []byte, at int) int {
	var one [utf8.UTFMax]byte
	from := 0
	for at > 0 && from < len(text) {
		_, n := utf8.DecodeRune(text[from:])
		at -= len(foldCase(one[:0], text[from:from+n]))
		from += n
	}
	return from
}

// excerpt returns a line for display, with what is at the offset.
func excerpt(line []byte, at int) string {
	line = bytes.TrimSuffix(line, []byte("\r"))
	if len(line) > MaxRevisionExcerpt {
		start := min(max(0, at-excerptLead), len(line)-MaxRevisionExcerpt)
		end := start + MaxRevisionExcerpt
		// Not inside a character, which has at most 3 more bytes.
		for i := 0; i < utf8.UTFMax-1 && start > 0 && !utf8.RuneStart(line[start]); i++ {
			start++
		}
		for i := 0; i < utf8.UTFMax-1 && end < len(line) && !utf8.RuneStart(line[end]); i++ {
			end--
		}
		line = line[start:end]
	}
	return strings.ToValidUTF8(string(line), "\uFFFD")
}
