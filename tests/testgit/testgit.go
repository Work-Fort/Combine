// Package testgit writes bare Git repositories for tests without starting Git, also with
// names and sizes that its commands don't make.
package testgit

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1" //nolint:gosec // Git's own
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Entry is an entry of a tree.
type Entry struct {
	Mode, Name, ID string
}

// Repo is a bare repository at Dir.
type Repo struct {
	Dir string
	t   testing.TB
}

// New makes an empty repository at dir, with the default branch main.
func New(t testing.TB, dir string) *Repo {
	t.Helper()
	r := &Repo{Dir: dir, t: t}
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.write("HEAD", []byte("ref: refs/heads/main\n"))
	r.write("config", []byte("[core]\n\trepositoryformatversion = 0\n\tbare = true\n"))
	return r
}

func (r *Repo) write(name string, content []byte) {
	r.t.Helper()
	path := filepath.Join(r.Dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// Borrow makes the objects of another repository available in r.
func (r *Repo) Borrow(from *Repo) {
	r.write("objects/info/alternates", []byte(filepath.Join(from.Dir, "objects")+"\n"))
}

// SetRefs replaces all refs. They are of commits, or of tags of commits.
func (r *Repo) SetRefs(refs map[string]string) {
	var lines []string
	for name, id := range refs {
		lines = append(lines, name+" "+id)
	}
	slices.Sort(lines)
	var b strings.Builder
	for _, l := range lines {
		name, id, _ := strings.Cut(l, " ")
		fmt.Fprintf(&b, "%s %s\n", id, name)
	}
	r.write("packed-refs", []byte(b.String()))
}

func (r *Repo) object(id, kind string, size int64, content []byte) {
	r.t.Helper()
	var b bytes.Buffer
	z := zlib.NewWriter(&b)
	_, _ = fmt.Fprintf(z, "%s %d\x00", kind, size)
	_, _ = z.Write(content)
	_ = z.Close()
	r.write("objects/"+id[:2]+"/"+id[2:], b.Bytes())
}

// Object adds an object and returns its ID.
func (r *Repo) Object(kind string, content []byte) string {
	r.t.Helper()
	h := sha1.New() //nolint:gosec // Git's own
	_, _ = fmt.Fprintf(h, "%s %d\x00", kind, len(content))
	_, _ = h.Write(content)
	id := hex.EncodeToString(h.Sum(nil))
	r.object(id, kind, int64(len(content)), content)
	return id
}

// Blob adds a file.
func (r *Repo) Blob(content string) string { return r.Object("blob", []byte(content)) }

// CutBlob adds a file that says it has size bytes, but only has content. Git can read its
// size and its start, and fails if it reads on.
func (r *Repo) CutBlob(id string, size int64, content string) {
	r.object(id, "blob", size, []byte(content))
}

// Tree adds a tree with the entries in this order.
func (r *Repo) Tree(entries ...Entry) string {
	r.t.Helper()
	var b bytes.Buffer
	for _, e := range entries {
		id, err := hex.DecodeString(e.ID)
		if err != nil {
			r.t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %s\x00%s", strings.TrimPrefix(e.Mode, "0"), e.Name, id)
	}
	return r.Object("tree", b.Bytes())
}

// Commit adds a commit. Commits with the same tree and parents differ by message.
func (r *Repo) Commit(tree, message string, parents ...string) string {
	r.t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "tree %s\n", tree)
	for _, p := range parents {
		fmt.Fprintf(&b, "parent %s\n", p)
	}
	const who = "Tester <tester@example.com> 1700000000 +0000"
	fmt.Fprintf(&b, "author %s\ncommitter %s\n\n%s\n", who, who, message)
	return r.Object("commit", []byte(b.String()))
}

// Tag adds an annotated tag of an object, without a ref.
func (r *Repo) Tag(name, kind, id string) string {
	r.t.Helper()
	return r.Object("tag", fmt.Appendf(nil, "object %s\ntype %s\ntag %s\ntagger Tester <tester@example.com> 1700000000 +0000\n\ntag\n", id, kind, name))
}
