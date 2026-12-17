package domain

import (
	"bufio"
	"errors"
	"io"
	"strconv"
	"strings"
)

// Structured diffs are the JSON diff contract shared by local pull request
// diffs, compare diffs, single-commit diffs and upstream pull request diffs.
// Word diffs and syntax highlighting are left to clients.

// File statuses of a DiffFile.
const (
	DiffStatusAdded    = "added"
	DiffStatusModified = "modified"
	DiffStatusDeleted  = "deleted"
	DiffStatusRenamed  = "renamed"
)

// Line types of a DiffLine.
const (
	DiffLineContext = "context"
	DiffLineAdd     = "add"
	DiffLineDel     = "del"
)

// StructuredDiff is a diff between two commits.
type StructuredDiff struct {
	BaseSHA      string `json:"base_sha"`
	HeadSHA      string `json:"head_sha"`
	MergeBaseSHA string `json:"merge_base_sha,omitempty"`
	// Truncated is true if any file is truncated or files are missing from
	// Files because there are more than the file cap.
	Truncated bool `json:"truncated"`
	// TotalFiles counts every changed file in scope, also those not listed.
	TotalFiles int        `json:"total_files"`
	Files      []DiffFile `json:"files"`
}

// DiffFile is the diff of one file. A truncated file has its additions and
// deletions counted but no hunks; load it with a path-scoped full diff.
type DiffFile struct {
	Path        string     `json:"path"`
	OldPath     string     `json:"old_path,omitempty"`
	Status      string     `json:"status"`
	IsBinary    bool       `json:"is_binary"`
	IsTruncated bool       `json:"is_truncated"`
	Additions   int        `json:"additions"`
	Deletions   int        `json:"deletions"`
	OldSHA      string     `json:"old_sha,omitempty"`
	NewSHA      string     `json:"new_sha,omitempty"`
	Hunks       []DiffHunk `json:"hunks"`
}

// DiffHunk is one hunk of a file diff.
type DiffHunk struct {
	Header   string     `json:"header"`
	OldStart int        `json:"old_start"`
	OldLines int        `json:"old_lines"`
	NewStart int        `json:"new_start"`
	NewLines int        `json:"new_lines"`
	Lines    []DiffLine `json:"lines"`
}

// DiffLine is one line of a hunk. Content has neither the diff sigil nor the
// line break. OldLine is set for context and del lines, NewLine for context
// and add lines; both are 1-based.
type DiffLine struct {
	Type    string `json:"type"`
	OldLine int    `json:"old_line,omitempty"`
	NewLine int    `json:"new_line,omitempty"`
	Content string `json:"content"`
}

// DiffLimits bound a structured diff. Files over a per-file limit, or that
// would take the diff over a total limit, are marked truncated and carry no
// hunks; nothing is dropped silently.
type DiffLimits struct {
	// MaxFiles is the number of files listed; further files are only
	// counted in TotalFiles.
	MaxFiles int
	// MaxFileLines and MaxFileBytes bound the hunk lines of one file.
	MaxFileLines int
	MaxFileBytes int
	// MaxTotalLines and MaxTotalBytes bound the hunk lines of all files.
	MaxTotalLines int
	MaxTotalBytes int
	// Path, if set, scopes the diff to the file with this new or old path.
	Path string
}

// Default and full-file diff limits.
const (
	DefaultDiffMaxFiles      = 1000
	DefaultDiffMaxFileLines  = 3000
	DefaultDiffMaxFileBytes  = 512 << 10
	DefaultDiffMaxTotalLines = 20000
	DefaultDiffMaxTotalBytes = 4 << 20
	// FullDiffMaxLines and FullDiffMaxBytes bound a single file loaded in
	// full, which keeps memory bounded even then.
	FullDiffMaxLines = 50000
	FullDiffMaxBytes = 10 << 20
)

// DefaultDiffLimits are the limits of a whole diff. path, if set, scopes it
// to one file.
func DefaultDiffLimits(path string) DiffLimits {
	return DiffLimits{
		MaxFiles:      DefaultDiffMaxFiles,
		MaxFileLines:  DefaultDiffMaxFileLines,
		MaxFileBytes:  DefaultDiffMaxFileBytes,
		MaxTotalLines: DefaultDiffMaxTotalLines,
		MaxTotalBytes: DefaultDiffMaxTotalBytes,
		Path:          path,
	}
}

// FullFileDiffLimits load the full diff of the file at path, up to
// FullDiffMaxLines and FullDiffMaxBytes.
func FullFileDiffLimits(path string) DiffLimits {
	return DiffLimits{
		MaxFiles:      DefaultDiffMaxFiles,
		MaxFileLines:  FullDiffMaxLines,
		MaxFileBytes:  FullDiffMaxBytes,
		MaxTotalLines: FullDiffMaxLines,
		MaxTotalBytes: FullDiffMaxBytes,
		Path:          path,
	}
}

// ErrInvalidDiff is returned for malformed unified diffs.
var ErrInvalidDiff = errors.New("invalid diff")

// DiffBuilder builds a StructuredDiff within limits from git diff output or
// from per-file unified patches.
type DiffBuilder struct {
	lim DiffLimits
	out StructuredDiff

	cur        *DiffFile
	curHunk    *DiffHunk
	remOld     int
	remNew     int
	oldLine    int
	newLine    int
	fileLines  int
	fileBytes  int
	totalLines int
	totalBytes int
	// headerOld and headerNew are the paths of the diff --git line.
	headerOld, headerNew string
}

// NewDiffBuilder returns a builder for a diff within lim.
func NewDiffBuilder(lim DiffLimits) *DiffBuilder {
	return &DiffBuilder{lim: lim, out: StructuredDiff{Files: []DiffFile{}}}
}

// MarkTruncated marks the diff truncated, e.g. when a forge caps its files.
func (b *DiffBuilder) MarkTruncated() { b.out.Truncated = true }

// Result finishes the diff and returns it.
func (b *DiffBuilder) Result() *StructuredDiff {
	b.finishFile()
	out := b.out
	return &out
}

func (b *DiffBuilder) startFile() {
	b.finishFile()
	b.cur = &DiffFile{Status: DiffStatusModified, Hunks: []DiffHunk{}}
	b.curHunk = nil
	b.remOld, b.remNew = 0, 0
	b.fileLines, b.fileBytes = 0, 0
	b.headerOld, b.headerNew = "", ""
}

// fillPath sets the path of f from the diff --git line if no other line
// named it.
func (b *DiffBuilder) fillPath(f *DiffFile) {
	if f.Path == "" {
		f.Path = b.headerNew
		if f.Path == "" {
			f.Path = b.headerOld
		}
	}
}

func (b *DiffBuilder) matches(f *DiffFile) bool {
	return b.lim.Path == "" || f.Path == b.lim.Path || (f.OldPath != "" && f.OldPath == b.lim.Path)
}

func (b *DiffBuilder) finishFile() {
	f := b.cur
	if f == nil {
		return
	}
	b.cur, b.curHunk = nil, nil
	b.fillPath(f)
	if f.Status == DiffStatusRenamed && f.OldPath == f.Path {
		f.OldPath = ""
		f.Status = DiffStatusModified
	}
	if !b.matches(f) {
		b.release()
		return
	}
	b.out.TotalFiles++
	if len(b.out.Files) >= b.lim.MaxFiles {
		b.release()
		b.out.Truncated = true
		return
	}
	if f.IsTruncated {
		b.out.Truncated = true
	}
	b.out.Files = append(b.out.Files, *f)
}

// release gives the budget of the current file's hunks back.
func (b *DiffBuilder) release() {
	b.totalLines -= b.fileLines
	b.totalBytes -= b.fileBytes
	b.fileLines, b.fileBytes = 0, 0
}

// truncateFile drops the hunks of the current file and keeps counting.
func (b *DiffBuilder) truncateFile() {
	f := b.cur
	f.IsTruncated = true
	f.Hunks = []DiffHunk{}
	b.curHunk = nil
	b.release()
}

// startHunk parses a hunk header line.
func (b *DiffBuilder) startHunk(line string) error {
	h, err := parseHunkHeader(line)
	if err != nil {
		return err
	}
	b.remOld, b.remNew = h.OldLines, h.NewLines
	b.oldLine, b.newLine = h.OldStart, h.NewStart
	if b.cur.IsTruncated {
		return nil
	}
	b.fillPath(b.cur)
	if b.lim.Path != "" && !b.matches(b.cur) {
		// Not in scope: count, but do not keep, its lines.
		b.cur.IsTruncated = true
		return nil
	}
	b.cur.Hunks = append(b.cur.Hunks, h)
	b.curHunk = &b.cur.Hunks[len(b.cur.Hunks)-1]
	return nil
}

// addLine adds a hunk line whose full length was size bytes.
func (b *DiffBuilder) addLine(typ, content string, size int) {
	dl := DiffLine{Type: typ, Content: content}
	switch typ {
	case DiffLineContext:
		dl.OldLine, dl.NewLine = b.oldLine, b.newLine
		b.oldLine++
		b.newLine++
		b.remOld--
		b.remNew--
	case DiffLineAdd:
		dl.NewLine = b.newLine
		b.newLine++
		b.remNew--
		b.cur.Additions++
	case DiffLineDel:
		dl.OldLine = b.oldLine
		b.oldLine++
		b.remOld--
		b.cur.Deletions++
	}
	if b.cur.IsTruncated || b.curHunk == nil {
		return
	}
	lines, bytes := b.fileLines+1, b.fileBytes+size
	if lines > b.lim.MaxFileLines || bytes > b.lim.MaxFileBytes ||
		b.totalLines+1 > b.lim.MaxTotalLines || b.totalBytes+size > b.lim.MaxTotalBytes {
		b.truncateFile()
		return
	}
	b.fileLines, b.fileBytes = lines, bytes
	b.totalLines++
	b.totalBytes += size
	b.curHunk.Lines = append(b.curHunk.Lines, dl)
}

func (b *DiffBuilder) inHunk() bool { return b.remOld > 0 || b.remNew > 0 }

// hunkLine handles a line inside a hunk, reporting false if it is not one.
func (b *DiffBuilder) hunkLine(line string, size int) bool {
	if !b.inHunk() {
		return false
	}
	switch {
	case line == "":
		// Some tools strip the space of empty context lines.
		b.addLine(DiffLineContext, "", 1)
	case line[0] == ' ':
		b.addLine(DiffLineContext, line[1:], size)
	case line[0] == '+':
		b.addLine(DiffLineAdd, line[1:], size)
	case line[0] == '-':
		b.addLine(DiffLineDel, line[1:], size)
	case line[0] == '\\':
		// "\ No newline at end of file"
	default:
		return false
	}
	return true
}

// maxLineRead bounds the bytes of one diff line kept in memory; longer lines
// are always over a file's byte budget.
func (b *DiffBuilder) maxLineRead() int {
	n := max(b.lim.MaxFileBytes, b.lim.MaxTotalBytes) + 1
	return max(n, 4096)
}

// ParseGit reads unified git diff output (diff --git, with a/ and b/
// prefixes, without colour) into the diff.
func (b *DiffBuilder) ParseGit(r io.Reader) error {
	br := bufio.NewReaderSize(r, 64<<10)
	limit := b.maxLineRead()
	for {
		line, size, err := readDiffLine(br, limit)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if size > 0 {
			if perr := b.gitLine(line, size); perr != nil {
				return perr
			}
		}
		if err != nil {
			return nil
		}
	}
}

func (b *DiffBuilder) gitLine(line string, size int) error {
	if b.cur != nil && b.hunkLine(line, size) {
		return nil
	}
	if strings.HasPrefix(line, "diff --git ") {
		b.startFile()
		b.headerOld, b.headerNew = parseGitHeaderPaths(strings.TrimPrefix(line, "diff --git "))
		return nil
	}
	if b.cur == nil {
		// Anything before the first file, e.g. a commit header.
		return nil
	}
	f := b.cur
	switch {
	case strings.HasPrefix(line, "@@ "):
		return b.startHunk(line)
	case strings.HasPrefix(line, `\`):
	case strings.HasPrefix(line, "new file mode "):
		f.Status = DiffStatusAdded
	case strings.HasPrefix(line, "deleted file mode "):
		f.Status = DiffStatusDeleted
	case strings.HasPrefix(line, "rename from "):
		f.Status = DiffStatusRenamed
		f.OldPath = unquoteDiffPath(strings.TrimPrefix(line, "rename from "))
	case strings.HasPrefix(line, "rename to "):
		f.Status = DiffStatusRenamed
		f.Path = unquoteDiffPath(strings.TrimPrefix(line, "rename to "))
	case strings.HasPrefix(line, "copy from "):
		f.Status = DiffStatusAdded
		f.OldPath = unquoteDiffPath(strings.TrimPrefix(line, "copy from "))
	case strings.HasPrefix(line, "copy to "):
		f.Status = DiffStatusAdded
		f.Path = unquoteDiffPath(strings.TrimPrefix(line, "copy to "))
	case strings.HasPrefix(line, "index "):
		old, nw := parseIndexLine(strings.TrimPrefix(line, "index "))
		f.OldSHA, f.NewSHA = old, nw
	case strings.HasPrefix(line, "--- "):
		if p := stripDiffPrefix(strings.TrimPrefix(line, "--- "), "a/"); p != "" && f.Status != DiffStatusRenamed && f.OldPath == "" {
			b.headerOld = p
		}
	case strings.HasPrefix(line, "+++ "):
		if p := stripDiffPrefix(strings.TrimPrefix(line, "+++ "), "b/"); p != "" && f.Path == "" {
			f.Path = p
		}
	case strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch":
		f.IsBinary = true
	}
	return nil
}

// ParsePatch adds a file from its metadata and unified patch, as forges
// report them. patch holds only hunks. meta's Additions and Deletions are
// kept when patch is empty; otherwise they are counted from it.
func (b *DiffBuilder) ParsePatch(meta DiffFile, patch string) error {
	b.startFile()
	f := b.cur
	*f = meta
	f.Hunks = []DiffHunk{}
	if patch == "" {
		return nil
	}
	f.Additions, f.Deletions = 0, 0
	sr := bufio.NewReaderSize(strings.NewReader(patch), 64<<10)
	limit := b.maxLineRead()
	for {
		line, size, err := readDiffLine(sr, limit)
		if line != "" || size > 0 || err == nil {
			if !b.hunkLine(line, size) {
				switch {
				case strings.HasPrefix(line, "@@ "):
					if herr := b.startHunk(line); herr != nil {
						return herr
					}
				case strings.HasPrefix(line, `\`), line == "":
				default:
					return ErrInvalidDiff
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// readDiffLine reads a line without its line break, keeping at most limit
// bytes of it. size is the full length of the line plus its break.
func readDiffLine(br *bufio.Reader, limit int) (string, int, error) {
	var buf []byte
	size := 0
	for {
		chunk, err := br.ReadSlice('\n')
		size += len(chunk)
		if room := limit - len(buf); room > 0 {
			buf = append(buf, chunk[:min(len(chunk), room)]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		buf = trimLineBreak(buf, size, limit)
		return string(buf), size, err
	}
}

func trimLineBreak(buf []byte, size, limit int) []byte {
	if size > limit {
		// Clipped: the break, if any, is not in buf.
		return buf
	}
	if n := len(buf); n > 0 && buf[n-1] == '\n' {
		buf = buf[:n-1]
	}
	return buf
}

// parseHunkHeader parses "@@ -a[,b] +c[,d] @@ section".
func parseHunkHeader(line string) (DiffHunk, error) {
	h := DiffHunk{Header: line, Lines: []DiffLine{}}
	rest := strings.TrimPrefix(line, "@@ ")
	end := strings.Index(rest, " @@")
	if end < 0 {
		return h, ErrInvalidDiff
	}
	fields := strings.Fields(rest[:end])
	if len(fields) != 2 || !strings.HasPrefix(fields[0], "-") || !strings.HasPrefix(fields[1], "+") {
		return h, ErrInvalidDiff
	}
	var err error
	if h.OldStart, h.OldLines, err = parseRange(fields[0][1:]); err != nil {
		return h, err
	}
	if h.NewStart, h.NewLines, err = parseRange(fields[1][1:]); err != nil {
		return h, err
	}
	return h, nil
}

func parseRange(s string) (start, count int, err error) {
	a, c, ok := strings.Cut(s, ",")
	start, err = strconv.Atoi(a)
	if err != nil || start < 0 {
		return 0, 0, ErrInvalidDiff
	}
	count = 1
	if ok {
		count, err = strconv.Atoi(c)
		if err != nil || count < 0 {
			return 0, 0, ErrInvalidDiff
		}
	}
	return start, count, nil
}

// parseIndexLine parses "old..new[ mode]", dropping all-zero IDs.
func parseIndexLine(s string) (string, string) {
	s, _, _ = strings.Cut(s, " ")
	old, nw, ok := strings.Cut(s, "..")
	if !ok {
		return "", ""
	}
	return nonZeroID(old), nonZeroID(nw)
}

func nonZeroID(id string) string {
	if strings.Trim(id, "0") == "" {
		return ""
	}
	return id
}

// stripDiffPrefix unquotes the path of a ---/+++ line and drops prefix;
// /dev/null is "".
func stripDiffPrefix(s, prefix string) string {
	s = strings.TrimSuffix(s, "\t")
	if s == "/dev/null" {
		return ""
	}
	s = unquoteDiffPath(s)
	return strings.TrimPrefix(s, prefix)
}

// unquoteDiffPath undoes git's C-style quoting of unusual paths.
func unquoteDiffPath(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	return s
}

// parseGitHeaderPaths parses the paths of "a/old b/new". Unquoted paths
// with spaces are only unambiguous when both are equal, which is when it
// matters: renames carry rename from/to lines.
func parseGitHeaderPaths(s string) (string, string) {
	if strings.HasPrefix(s, `"`) {
		old, rest, ok := cutQuoted(s)
		if !ok {
			return "", ""
		}
		nw := strings.TrimPrefix(rest, " ")
		if strings.HasPrefix(nw, `"`) {
			nw, _, _ = cutQuoted(nw)
		}
		return strings.TrimPrefix(old, "a/"), strings.TrimPrefix(nw, "b/")
	}
	if strings.HasSuffix(s, `"`) {
		if i := strings.Index(s, ` "`); i >= 0 {
			nw, _, _ := cutQuoted(s[i+1:])
			return strings.TrimPrefix(s[:i], "a/"), strings.TrimPrefix(nw, "b/")
		}
	}
	if len(s) >= 5 && (len(s)-5)%2 == 0 {
		n := (len(s) - 5) / 2
		old, sep, nw := s[:2+n], s[2+n:5+n], s[5+n:]
		if strings.HasPrefix(old, "a/") && sep == " b/" && old[2:] == nw {
			return nw, nw
		}
	}
	if i := strings.Index(s, " b/"); i >= 0 {
		return strings.TrimPrefix(s[:i], "a/"), s[i+3:]
	}
	return "", ""
}

// cutQuoted unquotes the leading quoted string of s.
func cutQuoted(s string) (string, string, bool) {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			u, err := strconv.Unquote(s[:i+1])
			if err != nil {
				return "", "", false
			}
			return u, s[i+1:], true
		}
	}
	return "", "", false
}
