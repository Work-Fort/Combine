package objectgit

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/objectstore"
)

// git runs the real Git, which these tests compare with.
func git(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_AUTHOR_DATE=1700000000 +0000",
		"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com", "GIT_COMMITTER_DATE=1700000000 +0000")
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, &stderr)
	}
	return string(out)
}

// fixture is a repository with a few commits that change parts of the same files, so that
// Git makes deltas. The last commit is tagged v1.
type fixture struct {
	dir     string
	commits []string
}

func newFixture(t *testing.T, commits int) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir()}
	git(t, f.dir, "", "init", "-q", "-b", "main")
	random := rand.New(rand.NewPCG(1, 2))
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d %x", i, random.Uint64())
	}
	for i := range commits {
		for range 5 {
			lines[random.IntN(len(lines))] = fmt.Sprintf("changed in %d %x", i, random.Uint64())
		}
		f.write(t, "big.txt", strings.Join(lines, "\n"))
		f.write(t, "dir/small.txt", fmt.Sprint("small ", i))
		f.write(t, "dir/same.txt", "same")
		git(t, f.dir, "", "add", ".")
		git(t, f.dir, "", "commit", "-q", "-m", fmt.Sprint("commit ", i))
		f.commits = append(f.commits, strings.TrimSpace(git(t, f.dir, "", "rev-parse", "HEAD")))
	}
	git(t, f.dir, "", "tag", "-a", "-m", "one", "v1")
	return f
}

func (f *fixture) write(t *testing.T, name, content string) {
	t.Helper()
	name = filepath.Join(f.dir, name)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// pack returns a pack of the revisions, one per line.
func (f *fixture) pack(t *testing.T, revs string, flags ...string) []byte {
	t.Helper()
	args := append([]string{"pack-objects", "--stdout", "--revs", "-q", "--no-reuse-delta", "--window=20"}, flags...)
	return []byte(git(t, f.dir, revs+"\n", args...))
}

// objects returns the IDs that the revisions reach.
func (f *fixture) objects(t *testing.T, revs ...string) []OID {
	t.Helper()
	var ids []OID
	for line := range strings.Lines(git(t, f.dir, "", append([]string{"rev-list", "--objects"}, revs...)...)) {
		ids = append(ids, mustOID(t, line[:40]))
	}
	return ids
}

func mustOID(t *testing.T, s string) OID {
	t.Helper()
	id, ok := ParseOID(s)
	if !ok {
		t.Fatalf("bad ID %q", s)
	}
	return id
}

// testEngine fails the test if any memory is still in use at the end.
func testEngine(t *testing.T, store domain.ObjectStore, change func(*Limits)) *Engine {
	t.Helper()
	limits := DefaultLimits()
	limits.BlockBytes = 1000 // so that objects cross the ends of blocks
	if change != nil {
		change(&limits)
	}
	e, err := New(store, domain.NoQuota{}, "fort", limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e.memory != nil && e.memory.used != 0 {
			t.Errorf("%d bytes of memory are still in use", e.memory.used)
		}
	})
	return e
}

func options(push string, base *View, tips ...OID) ReceiveOptions {
	return ReceiveOptions{RepoID: 7, Generation: 1, PushID: push, ReservationID: "r-" + push, Base: base, Tips: tips}
}

// publish receives and promotes a pack.
func publish(t *testing.T, e *Engine, pack []byte, opts ReceiveOptions) domain.GitPack {
	t.Helper()
	s, err := e.Receive(t.Context(), bytes.NewReader(pack), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.Promote(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return *p
}

func viewOf(t *testing.T, e *Engine, packs ...domain.GitPack) *View {
	t.Helper()
	v, err := e.View(7, 1, packs)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func content(t *testing.T, store domain.ObjectStore, key string) []byte {
	t.Helper()
	o, err := store.GetObject(context.WithoutCancel(t.Context()), key)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Body.Close()
	var b bytes.Buffer
	if _, err := b.ReadFrom(o.Body); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// checkWithGit checks that Git makes the same index of a published pack, without any
// other objects.
func checkWithGit(t *testing.T, store *objectstore.Memory, p domain.GitPack) {
	t.Helper()
	dir := t.TempDir()
	name := filepath.Join(dir, "x.pack")
	if err := os.WriteFile(name, content(t, store, p.PackKey), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(git(t, dir, "", "index-pack", name)); got != p.ID {
		t.Errorf("Git gives the pack the ID %s, not %s", got, p.ID)
	}
	want, err := os.ReadFile(filepath.Join(dir, "x.idx"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content(t, store, p.IdxKey), want) {
		t.Error("the index is not the one that Git makes")
	}
}

// checkObjects reads objects and compares them with those of Git.
func checkObjects(t *testing.T, v *View, f *fixture, ids []OID) {
	t.Helper()
	var names, got strings.Builder
	for _, id := range ids {
		o, err := v.Read(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&names, id)
		fmt.Fprintf(&got, "%s %s %d\n%s\n", id, o.Type, len(o.Data), o.Data)
		o.Close()
	}
	if got.String() != git(t, f.dir, names.String(), "cat-file", "--batch") {
		t.Error("the objects are not those of Git")
	}
}

// rawEntry is an entry of a pack that is made by hand.
type rawEntry struct {
	typ  Type
	back int    // for an ofsDelta: how many entries before this one the base is
	base OID    // for a refDelta
	data []byte // without compression
	size int64  // what the header says, if it isn't the length of data
}

func blob(s string) rawEntry { return rawEntry{typ: Blob, data: []byte(s)} }

func rawPack(entries ...rawEntry) []byte {
	p := packHeader(uint32(len(entries)))
	var offsets []int
	for i, e := range entries {
		offsets = append(offsets, len(p))
		size := e.size
		if size == 0 {
			size = int64(len(e.data))
		}
		p = appendEntryHeader(p, e.typ, size)
		switch e.typ {
		case refDelta:
			p = append(p, e.base[:]...)
		case ofsDelta:
			back := len(p) // replaced below
			if e.back > 0 {
				back = offsets[i] - offsets[i-e.back]
			}
			b := []byte{byte(back & 0x7f)}
			for back >>= 7; back > 0; back >>= 7 {
				back--
				b = append([]byte{byte(back&0x7f) | 0x80}, b...)
			}
			p = append(p, b...)
		}
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		_, _ = w.Write(e.data)
		_ = w.Close()
		p = append(p, z.Bytes()...)
	}
	sum := sha1.Sum(p)
	return append(p, sum[:]...)
}

// rawDelta makes a delta that copies the whole base and adds a text.
func rawDelta(base int, add string) []byte {
	d := binary.AppendUvarint(nil, uint64(base))
	d = binary.AppendUvarint(d, uint64(base+len(add)))
	d = append(d, 0x80|0x10, byte(base)) // copy up to 255 bytes from the start
	return append(append(d, byte(len(add))), add...)
}

func blobID(data []byte) OID {
	return sha1.Sum(append(fmt.Appendf(nil, "blob %d\x00", len(data)), data...))
}

// gitMergeTree merges two commits. It returns the tree, or what Git says of a conflict.
func gitMergeTree(t *testing.T, dir, a, b string) (out string, conflict bool) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "merge-tree", "--write-tree", a, b)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	text, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return string(text), true
	}
	if err != nil {
		t.Fatalf("git merge-tree: %v", err)
	}
	return strings.TrimSpace(string(text)), false
}

// gitDiffNoIndex returns how Git compares two files.
func gitDiffNoIndex(t *testing.T, dir, a, b string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "diff", "--no-index", "--no-color", a, b)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("git diff: %v", err)
	}
	return string(out)
}
