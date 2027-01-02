package revisionfiles

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

var fullID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// gitDir is a bare repository to run Git in.
type gitDir string

// gitError is what Git said when it refused something.
type gitError struct {
	command, stderr string
}

func (e *gitError) Error() string { return "git " + e.command + ": " + e.stderr }

// command prepares Git without hooks, replacement objects or settings of the host.
func (d gitDir) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{
		"--git-dir=" + string(d), "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
	}, args...)...)
	cmd.Dir = string(d)
	// A fixed list: the environment of this process can hold credentials.
	cmd.Env = []string{
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_TERMINAL_PROMPT=0",
	}
	for _, name := range []string{"PATH", "TMPDIR", "TZ"} {
		if v := os.Getenv(name); v != "" {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// run gives Git stdin, and its output to read, which may stop early with an error. The
// error is a gitError if Git itself refused.
func (d gitDir) run(ctx context.Context, stdin io.Reader, read func(io.Reader) error, args ...string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := d.command(ctx, args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{b: &stderr}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start git %s: %w", args[0], err)
	}
	readErr := read(out)
	if readErr != nil {
		cancel()
	}
	err = cmd.Wait()
	if readErr != nil {
		return readErr
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 && ctx.Err() == nil {
		return &gitError{args[0], strings.TrimSpace(stderr.String())}
	}
	if err != nil {
		return fmt.Errorf("git %s: %w", args[0], err)
	}
	return nil
}

// limitedBuffer keeps the first bytes of what Git says.
type limitedBuffer struct{ b *bytes.Buffer }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.b.Write(p[:min(len(p), max(0, 4096-l.b.Len()))])
	return len(p), nil
}

// output returns the short output of Git.
func (d gitDir) output(ctx context.Context, args ...string) (string, error) {
	var out []byte
	err := d.run(ctx, nil, func(r io.Reader) (err error) {
		out, err = io.ReadAll(r)
		return err
	}, args...)
	return string(out), err
}

// eachID calls fn for the object IDs that Git writes, one in each line.
func (d gitDir) eachID(ctx context.Context, fn func(id string) error, args ...string) error {
	return d.run(ctx, nil, func(r io.Reader) error {
		lines := bufio.NewScanner(r)
		for lines.Scan() {
			if err := fn(lines.Text()); err != nil {
				return err
			}
		}
		return lines.Err()
	}, args...)
}

func isGitError(err error) bool {
	var g *gitError
	return errors.As(err, &g)
}

// isCommit reports whether id is a commit, not only something that leads to one.
func (d gitDir) isCommit(ctx context.Context, id string) (bool, error) {
	kind, err := d.output(ctx, "cat-file", "-t", id)
	if isGitError(err) {
		return false, nil
	}
	return strings.TrimSpace(kind) == "commit", err
}

func (d gitDir) isAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	_, err := d.output(ctx, "merge-base", "--is-ancestor", ancestor, descendant)
	var g *gitError
	if errors.As(err, &g) && g.stderr == "" {
		return false, nil
	}
	return err == nil, err
}

// chain follows the first parents from head to base, and returns the commits with the
// oldest first. It goes no further than a merge, a root, a commit that isn't in within, or
// one more than limit commits. The caller checks what came out.
func (d gitDir) chain(ctx context.Context, base, head string, within func(id string) bool, limit int) ([]domain.TransferCommit, error) {
	var out []domain.TransferCommit
	for id := head; id != base && within(id) && len(out) <= limit; {
		text, err := d.output(ctx, "cat-file", "commit", id)
		if err != nil {
			return nil, err
		}
		c := domain.TransferCommit{SHA: id}
		tree, rest, _ := strings.Cut(text, "\n")
		if c.Tree = strings.TrimPrefix(tree, "tree "); !fullID.MatchString(c.Tree) {
			return nil, errMalformed("a commit has no tree")
		}
		for {
			line, more, _ := strings.Cut(rest, "\n")
			parent, ok := strings.CutPrefix(line, "parent ")
			if !ok {
				break
			}
			if !fullID.MatchString(parent) {
				return nil, errMalformed("a commit has a wrong parent")
			}
			c.Parents, rest = append(c.Parents, parent), more
		}
		out = append(out, c)
		if len(c.Parents) != 1 {
			break
		}
		id = c.Parents[0]
	}
	slices.Reverse(out)
	return out, nil
}

// objects returns those that head reaches and base doesn't. known are the others that Git
// finds between them: base reaches them only through its history, such as an older version
// of a file that a commit restored.
func (d gitDir) objects(ctx context.Context, base, head string, limit int) (wanted map[string]bool, known []string, err error) {
	wanted = map[string]bool{}
	if err := d.eachID(ctx, func(id string) error {
		wanted[id] = true
		if len(wanted) > 4*limit { // some may be known, but not that many
			return domain.RefuseTransfer(domain.TransferLimitExceeded, domain.TransferLimitObjects)
		}
		return nil
	}, "rev-list", "--objects", "--no-object-names", head, "^"+base); err != nil {
		return nil, nil, err
	}
	err = d.eachID(ctx, func(id string) error {
		if wanted[id] {
			delete(wanted, id)
			known = append(known, id)
		}
		return nil
	}, "rev-list", "--use-bitmap-index", "--objects", "--no-object-names", base)
	return wanted, known, err
}

// packed returns the objects of the only pack of a repository that are before end.
func (d gitDir) packed(ctx context.Context, end int64) (map[string]bool, error) {
	pack, err := d.pack()
	if err != nil {
		return nil, err
	}
	index, err := os.Open(strings.TrimSuffix(pack, ".pack") + ".idx")
	if err != nil {
		return nil, err
	}
	defer index.Close() //nolint:errcheck
	out := map[string]bool{}
	err = d.run(ctx, index, func(r io.Reader) error {
		lines := bufio.NewScanner(r)
		for lines.Scan() {
			fields := strings.Fields(lines.Text())
			if len(fields) < 2 {
				return errors.New("git show-index: unknown output")
			}
			at, err := strconv.ParseInt(fields[0], 10, 64)
			if err != nil {
				return err
			}
			if at < end {
				out[fields[1]] = true
			}
		}
		return lines.Err()
	}, "show-index")
	return out, err
}

// maxPointer is the size that Git LFS pointers are below.
const maxPointer = 1024

// markUnsafe sets Unsafe for the commits with files that need more than Git's objects:
// submodules and Git LFS pointers. It looks at all files of each commit.
func (d gitDir) markUnsafe(ctx context.Context, commits []domain.TransferCommit) error {
	first := map[string]int{} // the first commit with a file of this content
	for i := range commits {
		if err := d.run(ctx, nil, func(r io.Reader) error {
			files := bufio.NewReader(r)
			for {
				entry, err := files.ReadString(0)
				if err == io.EOF && entry == "" {
					return nil
				}
				if err != nil {
					return err
				}
				info, name, _ := strings.Cut(strings.TrimSuffix(entry, "\x00"), "\t")
				fields := strings.Fields(info) // mode, type and ID
				if len(fields) != 3 {
					return errors.New("git ls-tree: unknown output")
				}
				if fields[0] == "160000" || strings.EqualFold(path.Base(name), ".gitmodules") {
					commits[i].Unsafe = true
				}
				if _, seen := first[fields[2]]; !seen && fields[1] == "blob" {
					first[fields[2]] = i
				}
			}
		}, "ls-tree", "-r", "-z", "--full-tree", commits[i].SHA); err != nil {
			return err
		}
	}

	var small strings.Builder
	if err := d.run(ctx, idLines(first), func(r io.Reader) error {
		lines := bufio.NewScanner(r)
		for lines.Scan() {
			id, size, _ := strings.Cut(lines.Text(), " ")
			n, err := strconv.ParseInt(size, 10, 64)
			if err != nil {
				return domain.RefuseTransfer(domain.TransferUnexpectedObjects, "") // it is missing
			}
			if n < maxPointer {
				small.WriteString(id + "\n")
			}
		}
		return lines.Err()
	}, "cat-file", "--batch-check=%(objectname) %(objectsize)"); err != nil {
		return err
	}
	return d.run(ctx, strings.NewReader(small.String()), func(r io.Reader) error {
		files := bufio.NewReader(r)
		for {
			line, err := files.ReadString('\n')
			if err == io.EOF && line == "" {
				return nil
			}
			if err != nil {
				return err
			}
			id, size, _ := strings.Cut(strings.TrimSpace(line), " ")
			n, err := strconv.Atoi(size)
			if err != nil || n < 0 || n >= maxPointer {
				return errors.New("git cat-file: unknown output")
			}
			content := make([]byte, n+1) // and a line end
			if _, err := io.ReadFull(files, content); err != nil {
				return err
			}
			if isPointer(content) {
				commits[first[id]].Unsafe = true
			}
		}
	}, "cat-file", "--batch=%(objectname) %(objectsize)")
}

// isPointer reports whether a file is a Git LFS pointer. It also finds those with
// extensions and of the first version, which domain.ParseLFSPointer doesn't read.
func isPointer(content []byte) bool {
	return (bytes.HasPrefix(content, []byte("version https://git-lfs.github.com/spec/")) ||
		bytes.HasPrefix(content, []byte("version https://hawser.github.com/spec/"))) &&
		bytes.Contains(content, []byte("\noid sha256:"))
}

func idLines(ids map[string]int) io.Reader {
	var b strings.Builder
	for id := range ids {
		b.WriteString(id + "\n")
	}
	return strings.NewReader(b.String())
}
