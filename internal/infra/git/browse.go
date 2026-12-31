package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Browsing helpers for the web UI: structured diffs, blob line windows,
// refs and commit logs. They run plumbing commands with the global Git
// configuration disabled.

// MaxBlobLineBytes bounds the content of one line of BlobLines.
const MaxBlobLineBytes = 64 << 10

// binarySniffBytes is how much of a blob is checked for NUL bytes, like Git.
const binarySniffBytes = 8000

func (r *Repository) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Path
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	return cmd
}

func exitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// validRev rejects revisions that could be read as options or break
// argument parsing.
func validRev(rev string) bool {
	return rev != "" && len(rev) <= 1024 && !strings.HasPrefix(rev, "-") && !strings.ContainsAny(rev, "\x00\n\r")
}

// ResolveCommit returns the commit ID rev names. Unknown revisions and
// revisions that are not commits return domain.ErrRevisionNotExist.
func (r *Repository) ResolveCommit(ctx context.Context, rev string) (string, error) {
	if !validRev(rev) {
		return "", domain.ErrRevisionNotExist
	}
	out, err := r.command(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}").Output()
	if err != nil {
		if exitCode(err) == 1 || exitCode(err) == 128 {
			return "", domain.ErrRevisionNotExist
		}
		return "", fmt.Errorf("rev-parse: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// BranchTips returns the tip commits of the given branches by branch name.
// Missing branches are left out.
func (r *Repository) BranchTips(ctx context.Context, branches []string) (map[string]string, error) {
	want := make(map[string]bool, len(branches))
	args := []string{"for-each-ref", "--format=%(objectname) %(refname)", "--"}
	for _, b := range branches {
		if ref := "refs/heads/" + b; !want[b] && b != "" && validRev(ref) {
			want[b] = true
			args = append(args, ref)
		}
	}
	tips := make(map[string]string, len(want))
	if len(want) == 0 {
		return tips, nil
	}
	out, err := r.command(ctx, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("for-each-ref: %w", err)
	}
	for line := range strings.Lines(string(out)) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		// A pattern also matches the branches below it: a matches a/b.
		if b := strings.TrimPrefix(ref, "refs/heads/"); want[b] {
			tips[b] = sha
		}
	}
	return tips, nil
}

// HasCommit reports whether the repository has commit id.
func (r *Repository) HasCommit(ctx context.Context, id string) bool {
	if !validRev(id) {
		return false
	}
	return r.command(ctx, "cat-file", "-e", "--end-of-options", id+"^{commit}").Run() == nil
}

// MergeBaseOf returns the best common ancestor of two commits, or "" if
// they have none.
func (r *Repository) MergeBaseOf(ctx context.Context, a, b string) (string, error) {
	if !validRev(a) || !validRev(b) {
		return "", domain.ErrRevisionNotExist
	}
	out, err := r.command(ctx, "merge-base", "--end-of-options", a, b).Output()
	if err != nil {
		if exitCode(err) == 1 {
			return "", nil
		}
		return "", fmt.Errorf("merge-base: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// EmptyTree returns the ID of the empty tree in the repository's object
// format, without writing it.
func (r *Repository) EmptyTree(ctx context.Context) (string, error) {
	cmd := r.command(ctx, "hash-object", "-t", "tree", "--stdin")
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("hash-object: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// StructuredDiff diffs the trees of from and to, which are commit or tree
// IDs, within lim. Renames are detected.
func (r *Repository) StructuredDiff(ctx context.Context, from, to string, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	if !validRev(from) || !validRev(to) {
		return nil, domain.ErrRevisionNotExist
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.command(ctx, "-c", "core.quotePath=false", "diff-tree", "-r", "-p", "-M", "--full-index",
		"--no-color", "--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/", from, to)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("diff-tree: %w", err)
	}
	b := domain.NewDiffBuilder(lim)
	perr := b.ParseGit(stdout)
	if perr != nil {
		cancel()
		_, _ = io.Copy(io.Discard, stdout)
	}
	werr := cmd.Wait()
	if perr != nil {
		return nil, fmt.Errorf("parse diff: %w", perr)
	}
	if werr != nil {
		return nil, fmt.Errorf("diff-tree: %w: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return b.Result(), nil
}

// limitedWriter keeps the first n bytes written to it.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// BlobLines returns lines start to end (1-based, inclusive) of the file at
// path in commit, and the file's line count. Binary files have no lines.
// Unknown paths return domain.ErrFileNotFound, paths of directories or submodules
// domain.ErrNotBlob.
func (r *Repository) BlobLines(ctx context.Context, commit, path string, start, end int) (*domain.BlobLines, error) {
	if !validRev(commit) || strings.ContainsAny(path, "\x00\n") {
		return nil, domain.ErrFileNotFound
	}
	spec := commit + ":" + path
	out, err := r.command(ctx, "cat-file", "-t", spec).Output()
	if err != nil {
		if exitCode(err) == 128 || exitCode(err) == 1 {
			return nil, domain.ErrFileNotFound
		}
		return nil, fmt.Errorf("cat-file: %w", err)
	}
	if strings.TrimSpace(string(out)) != "blob" {
		return nil, domain.ErrNotBlob
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.command(ctx, "cat-file", "blob", spec)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("cat-file: %w", err)
	}
	res, rerr := readBlobLines(stdout, start, end)
	if rerr != nil || res.IsBinary {
		cancel()
		_, _ = io.Copy(io.Discard, stdout)
		_ = cmd.Wait()
		return res, rerr
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("cat-file: %w", err)
	}
	return res, nil
}

func readBlobLines(rd io.Reader, start, end int) (*domain.BlobLines, error) {
	br := bufio.NewReaderSize(rd, 64<<10)
	res := &domain.BlobLines{Lines: []domain.BlobLine{}}
	head, err := br.Peek(binarySniffBytes)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, err
	}
	if bytes.IndexByte(head, 0) >= 0 {
		res.IsBinary = true
		return res, nil
	}
	for {
		n := res.TotalLines + 1
		var buf []byte
		size := 0
		var err error
		for {
			var chunk []byte
			chunk, err = br.ReadSlice('\n')
			size += len(chunk)
			if n >= start && n <= end {
				if room := MaxBlobLineBytes + 1 - len(buf); room > 0 {
					buf = append(buf, chunk[:min(len(chunk), room)]...)
				}
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				break
			}
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if size == 0 {
			return res, nil
		}
		res.TotalLines = n
		if n >= start && n <= end {
			buf = bytes.TrimSuffix(buf, []byte("\n"))
			line := domain.BlobLine{Line: n}
			if len(buf) > MaxBlobLineBytes {
				buf, line.Truncated = buf[:MaxBlobLineBytes], true
			}
			line.Content = string(buf)
			res.Lines = append(res.Lines, line)
		}
		if err != nil {
			return res, nil
		}
	}
}

// FindPaths returns the paths of up to limit files in the whole tree of commit, and whether
// there are more. Unless query is empty, only paths that contain it, ignoring case, count.
func (r *Repository) FindPaths(ctx context.Context, commit, query string, limit int) (paths []string, more bool, err error) {
	if !validRev(commit) {
		return nil, false, domain.ErrRevisionNotExist
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Not --name-only, which doesn't tell files from submodules.
	cmd := r.command(runCtx, "ls-tree", "-r", "-z", "--full-tree", commit)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, fmt.Errorf("ls-tree: %w", err)
	}
	paths, more, rerr := readPaths(stdout, strings.ToLower(query), limit)
	if more || rerr != nil {
		cancel() // the rest isn't needed
		_ = cmd.Wait()
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return paths, more, rerr
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if exitCode(err) == 128 {
			return nil, false, domain.ErrRevisionNotExist
		}
		return nil, false, fmt.Errorf("ls-tree: %w", err)
	}
	return paths, false, nil
}

// readPaths reads the output of git ls-tree -z up to the first match after limit.
// query is in lower case.
func readPaths(rd io.Reader, query string, limit int) (paths []string, more bool, err error) {
	br := bufio.NewReader(rd)
	for {
		entry, err := br.ReadString(0)
		if errors.Is(err, io.EOF) {
			return paths, false, nil // an unfinished entry means that Git failed
		}
		if err != nil {
			return nil, false, fmt.Errorf("ls-tree: %w", err)
		}
		info, path, _ := strings.Cut(strings.TrimSuffix(entry, "\x00"), "\t")
		fields := strings.Fields(info) // mode, type and ID
		if len(fields) != 3 {
			return nil, false, errors.New("ls-tree: unknown output")
		}
		if fields[1] != "blob" || !strings.Contains(strings.ToLower(path), query) {
			continue
		}
		if len(paths) == limit {
			return paths, true, nil
		}
		paths = append(paths, path)
	}
}

// ListRefs returns the refs under prefix (e.g. "refs/heads/") sorted by
// name, without the prefix. Annotated tags are peeled to their commit.
func (r *Repository) ListRefs(ctx context.Context, prefix string) ([]domain.RefInfo, error) {
	cmd := r.command(ctx, "for-each-ref", "--sort=refname", "--format=%(refname)%00%(objectname)%00%(*objectname)", prefix)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("for-each-ref: %w", err)
	}
	refs := []domain.RefInfo{}
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 {
			continue
		}
		sha := parts[1]
		if parts[2] != "" {
			sha = parts[2]
		}
		refs = append(refs, domain.RefInfo{Name: strings.TrimPrefix(parts[0], prefix), SHA: sha})
	}
	return refs, nil
}

const logFormat = "--format=%H%x1f%h%x1f%P%x1f%an%x1f%ae%x1f%aI%x1f%B"

// CommitLog returns up to limit commits reachable from revs after skipping skip,
// newest first. revs may hold exclusions such as "^base". A path that isn't empty is taken
// literally, and leaves only the commits that changed it.
func (r *Repository) CommitLog(ctx context.Context, revs []string, path string, skip, limit int) ([]domain.CommitInfo, error) {
	for _, rev := range revs {
		if !validRev(strings.TrimPrefix(rev, "^")) {
			return nil, domain.ErrRevisionNotExist
		}
	}
	args := []string{"--literal-pathspecs", "log", "-z", logFormat, "--skip=" + strconv.Itoa(skip), "-n", strconv.Itoa(limit), "--end-of-options"}
	args = append(append(args, revs...), "--")
	if path != "" {
		args = append(args, path)
	}
	out, err := r.command(ctx, args...).Output()
	if err != nil {
		if exitCode(err) == 128 {
			return nil, domain.ErrRevisionNotExist
		}
		return nil, fmt.Errorf("log: %w", err)
	}
	commits := []domain.CommitInfo{}
	for _, rec := range strings.Split(string(out), "\x00") {
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\x1f", 7)
		if len(f) != 7 {
			continue
		}
		date, _ := time.Parse(time.RFC3339, f[5])
		c := domain.CommitInfo{
			SHA: f[0], ShortSHA: f[1], Parents: strings.Fields(f[2]), Author: f[3], AuthorEmail: f[4],
			Date: date, Message: strings.TrimRight(f[6], "\n"),
		}
		if c.Parents == nil {
			c.Parents = []string{}
		}
		commits = append(commits, c)
	}
	return commits, nil
}

// CountRevs counts the commits reachable from revs.
func (r *Repository) CountRevs(ctx context.Context, revs []string) (int, error) {
	for _, rev := range revs {
		if !validRev(strings.TrimPrefix(rev, "^")) {
			return 0, domain.ErrRevisionNotExist
		}
	}
	args := append(append([]string{"rev-list", "--count", "--end-of-options"}, revs...), "--")
	out, err := r.command(ctx, args...).Output()
	if err != nil {
		return 0, fmt.Errorf("rev-list: %w", err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}
