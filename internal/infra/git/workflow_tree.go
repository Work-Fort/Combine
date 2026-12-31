package git

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// WorkflowTree reads the tree of one commit in a bare repository. It asks Git for
// objects by their ID only, so it never looks at refs, at a working tree or at what a
// symbolic link points to. It can be used by several goroutines.
type WorkflowTree struct {
	gitDir string
	commit string
	// root is the ID of the commit's tree.
	root string
}

var _ domain.WorkflowCommitTree = (*WorkflowTree)(nil)

// NewWorkflowTree returns the tree of a commit in the bare repository at gitDir. The
// commit is a full lowercase SHA-1. Anything else, also the name of a branch or the ID
// of a tag, tree or blob, returns domain.ErrRevisionNotExist.
func NewWorkflowTree(ctx context.Context, gitDir, commit string) (*WorkflowTree, error) {
	if !domain.ValidCommitID(commit) {
		return nil, domain.ErrRevisionNotExist
	}
	gitDir, err := filepath.Abs(gitDir)
	if err != nil {
		return nil, err
	}
	if err := checkBare(ctx, gitDir); err != nil {
		return nil, err
	}
	t := &WorkflowTree{gitDir: gitDir, commit: commit}
	err = t.withObjects(ctx, func(o *objectReader) error {
		id, kind, _, err := o.ask("info", commit)
		if errors.Is(err, errObjectMissing) {
			return domain.ErrRevisionNotExist
		}
		if err != nil {
			return err
		}
		// In a SHA-256 repository, 40 digits are an abbreviation.
		if id != commit || kind != "commit" {
			return domain.ErrRevisionNotExist
		}
		t.root, _, _, err = o.ask("info", commit+"^{tree}")
		return err
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

func checkBare(ctx context.Context, gitDir string) error {
	var stderr bytes.Buffer
	cmd := workflowTreeCommand(ctx, gitDir, "rev-parse", "--is-bare-repository")
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	out, err := cmd.Output()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case exitCode(err) == 128:
		return fmt.Errorf("%w: %s", ErrNotAGitRepository, strings.TrimSpace(stderr.String()))
	case err != nil:
		return fmt.Errorf("rev-parse: %w", err)
	case strings.TrimSpace(string(out)) != "true":
		return fmt.Errorf("%w: it isn't bare", ErrNotAGitRepository)
	}
	return nil
}

// workflowTreeCommand returns a command that only depends on the repository, and never
// fetches objects that are missing. Its environment is a fixed list: the environment of
// this process can hold credentials, so only PATH is taken from it.
func workflowTreeCommand(ctx context.Context, gitDir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{
		"--git-dir=" + gitDir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
	}, args...)...)
	cmd.Env = []string{
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
	}
	if p := os.Getenv("PATH"); p != "" {
		cmd.Env = append(cmd.Env, "PATH="+p)
	}
	return cmd
}

// Commit implements domain.WorkflowCommitTree.
func (t *WorkflowTree) Commit() string { return t.commit }

// Entry implements domain.WorkflowCommitTree.
func (t *WorkflowTree) Entry(ctx context.Context, name string) (domain.WorkflowTreeEntry, error) {
	var out domain.WorkflowTreeEntry
	err := t.withObjects(ctx, func(o *objectReader) error {
		e, err := t.find(o, name)
		if err != nil {
			return err
		}
		out, err = o.entry(name, e)
		return err
	})
	if err != nil {
		return domain.WorkflowTreeEntry{}, err
	}
	return out, nil
}

// List implements domain.WorkflowCommitTree.
func (t *WorkflowTree) List(ctx context.Context, dir string, limit int) ([]domain.WorkflowTreeEntry, error) {
	var out []domain.WorkflowTreeEntry
	err := t.withObjects(ctx, func(o *objectReader) error {
		id := t.root
		if dir != "" {
			e, err := t.find(o, dir)
			if err != nil {
				return err
			}
			if e.mode != domain.GitModeDirectory {
				return domain.ErrFileNotFound
			}
			id = e.id
		}
		var found []rawEntry
		err := o.tree(id, func(e rawEntry) error {
			if len(found) >= limit {
				return domain.ErrWorkflowLimit
			}
			found = append(found, e)
			return nil
		})
		if err != nil {
			return err
		}
		out = make([]domain.WorkflowTreeEntry, 0, len(found))
		for _, raw := range found {
			// Not path.Join, which would change a strange name.
			name := raw.name
			if dir != "" {
				name = dir + "/" + name
			}
			e, err := o.entry(name, raw)
			if err != nil {
				return err
			}
			out = append(out, e)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Git sorts directories as if their names ended in a slash.
	slices.SortFunc(out, func(a, b domain.WorkflowTreeEntry) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// ReadBlob implements domain.WorkflowCommitTree. Only regular files have content:
// anything else returns domain.ErrFileNotFound.
func (t *WorkflowTree) ReadBlob(ctx context.Context, name string, limit int64) ([]byte, error) {
	var out []byte
	err := t.withObjects(ctx, func(o *objectReader) error {
		e, err := t.find(o, name)
		if err != nil {
			return err
		}
		if !e.mode.Regular() {
			return domain.ErrFileNotFound
		}
		size, err := o.blobSize(e.id)
		if err != nil {
			return err
		}
		if size > limit {
			return domain.ErrWorkflowLimit
		}
		out, err = o.blob(e.id, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// find walks down to the entry at a path. It only goes through directories.
func (t *WorkflowTree) find(o *objectReader, name string) (rawEntry, error) {
	if !validTreePath(name) {
		return rawEntry{}, domain.ErrFileNotFound
	}
	at := rawEntry{mode: domain.GitModeDirectory, id: t.root}
	for part := range strings.SplitSeq(name, "/") {
		if at.mode != domain.GitModeDirectory {
			return rawEntry{}, domain.ErrFileNotFound
		}
		var next *rawEntry
		err := o.tree(at.id, func(e rawEntry) error {
			if next == nil && e.name == part {
				next = &e
			}
			return nil
		})
		if err != nil {
			return rawEntry{}, err
		}
		if next == nil {
			return rawEntry{}, domain.ErrFileNotFound
		}
		at = *next
	}
	return at, nil
}

// validTreePath reports whether name is a plain relative path. Only a slash separates
// directories in a tree. A backslash is a normal character of a name, and safe, because
// names are only compared with entries and never used as paths on the host.
func validTreePath(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasPrefix(name, "../") && !strings.HasPrefix(name, "/") &&
		path.Clean(name) == name && !strings.Contains(name, "\x00")
}

// rawEntry is an entry as it is stored in a tree.
type rawEntry struct {
	mode     domain.GitFileMode
	name, id string
}

var errObjectMissing = errors.New("object is missing")

// objectReader asks one git cat-file process for objects by ID.
type objectReader struct {
	in  io.WriteCloser
	out *bufio.Reader
}

func (t *WorkflowTree) withObjects(ctx context.Context, fn func(*objectReader) error) error {
	return withObjects(ctx, t.gitDir, fn)
}

// withObjects runs fn with an objectReader that ends with it. If ctx ended, that is the
// error. options are for Git, before the command.
func withObjects(ctx context.Context, gitDir string, fn func(*objectReader) error, options ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := workflowTreeCommand(run, gitDir, append(options, "cat-file", "--batch-command")...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cat-file: %w", err)
	}
	err = fn(&objectReader{in: in, out: bufio.NewReader(out)})
	// Every answer was checked while it was read, and the process only reads. So it can
	// be stopped at any point, and how it ends says nothing.
	cancel()
	_ = cmd.Wait()
	switch {
	case err == nil, errors.Is(err, domain.ErrFileNotFound), errors.Is(err, domain.ErrWorkflowLimit), errors.Is(err, domain.ErrRevisionNotExist):
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	}
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return fmt.Errorf("cat-file: %w: %s", err, msg)
	}
	return fmt.Errorf("cat-file: %w", err)
}

// ask sends a command for an object and reads the first line of the answer. After
// "contents", the object and a newline follow.
func (o *objectReader) ask(command, object string) (id, kind string, size int64, err error) {
	if _, err := io.WriteString(o.in, command+" "+object+"\n"); err != nil {
		return "", "", 0, err
	}
	line, err := o.out.ReadString('\n')
	if err != nil {
		return "", "", 0, noEOF(err)
	}
	f := strings.Fields(line)
	if len(f) == 2 && f[1] == "missing" {
		return "", "", 0, fmt.Errorf("%s: %w", object, errObjectMissing)
	}
	if len(f) != 3 {
		return "", "", 0, fmt.Errorf("unexpected answer for %s: %q", object, line)
	}
	size, err = strconv.ParseInt(f[2], 10, 64)
	if err != nil || size < 0 {
		return "", "", 0, fmt.Errorf("unexpected size of %s: %q", object, f[2])
	}
	return f[0], f[1], size, nil
}

// noEOF is for places where the output must not end.
func noEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func (o *objectReader) endOfContents() error {
	b, err := o.out.ReadByte()
	if err != nil {
		return noEOF(err)
	}
	if b != '\n' {
		return errors.New("an object is longer than its size")
	}
	return nil
}

// errStopTree ends a tree early, without an error.
var errStopTree = errors.New("stop reading the tree")

// tree calls fn for each entry of a tree. git ls-tree isn't used because it changes
// unusual modes such as 0100664. If fn returns errStopTree, the other entries are skipped.
// If it fails otherwise, the reader can't be used any more.
func (o *objectReader) tree(id string, fn func(rawEntry) error) error {
	_, kind, size, err := o.ask("contents", id)
	if err != nil {
		return err
	}
	if kind != "tree" {
		return fmt.Errorf("%s is a %s, not a tree", id, kind)
	}
	body := bufio.NewReader(io.LimitReader(o.out, size))
	for {
		head, err := body.ReadString(0)
		if errors.Is(err, io.EOF) && head == "" {
			return o.endOfContents()
		}
		if err != nil {
			return noEOF(err)
		}
		var oid [20]byte
		if _, err := io.ReadFull(body, oid[:]); err != nil {
			return noEOF(err)
		}
		mode, name, ok := strings.Cut(strings.TrimSuffix(head, "\x00"), " ")
		bits, err := strconv.ParseUint(mode, 8, 32)
		if !ok || err != nil {
			return fmt.Errorf("tree %s has a malformed entry", id)
		}
		if err := fn(rawEntry{mode: domain.GitFileMode(bits), name: name, id: hex.EncodeToString(oid[:])}); errors.Is(err, errStopTree) {
			if _, err := io.Copy(io.Discard, body); err != nil {
				return err
			}
			return o.endOfContents()
		} else if err != nil {
			return err
		}
	}
}

// entry adds the size, which a tree doesn't have.
func (o *objectReader) entry(name string, e rawEntry) (domain.WorkflowTreeEntry, error) {
	out := domain.WorkflowTreeEntry{Path: name, Mode: e.mode}
	if !e.mode.Regular() && e.mode != domain.GitModeSymlink {
		return out, nil
	}
	var err error
	out.Size, err = o.blobSize(e.id)
	return out, err
}

func (o *objectReader) blobSize(id string) (int64, error) {
	_, kind, size, err := o.ask("info", id)
	if err == nil && kind != "blob" {
		err = fmt.Errorf("%s is a %s, not a blob", id, kind)
	}
	return size, err
}

// blob returns a blob, and never reads more than limit bytes of it.
func (o *objectReader) blob(id string, limit int64) ([]byte, error) {
	_, kind, size, err := o.ask("contents", id)
	if err != nil {
		return nil, err
	}
	if kind != "blob" {
		return nil, fmt.Errorf("%s is a %s, not a blob", id, kind)
	}
	if size > limit {
		return nil, domain.ErrWorkflowLimit
	}
	raw, err := io.ReadAll(io.LimitReader(o.out, size))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) != size {
		return nil, io.ErrUnexpectedEOF
	}
	return raw, o.endOfContents()
}
