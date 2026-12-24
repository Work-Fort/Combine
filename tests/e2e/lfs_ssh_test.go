package e2e

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// lfsSSHUser is a user whose Git and Git LFS commands use SSH only.
type lfsSSHUser struct {
	keyPath string
	env     []string
}

func newLFSSSHUser(t *testing.T, d *harness.Daemon, name string) *lfsSSHUser {
	t.Helper()
	dir := t.TempDir()
	pubPath, keyPath, err := harness.GenerateSSHKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	d.APIClient(t, name).AddKey(t, strings.TrimSpace(string(pub)))
	u := &lfsSSHUser{keyPath: keyPath, env: append(scrubbedEnviron(),
		"GIT_CONFIG_GLOBAL="+filepath.Join(dir, "gitconfig"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_SSH_COMMAND=ssh -i "+keyPath+" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null",
	)}
	u.git(t, dir, "config", "--global", "user.name", name)
	u.git(t, dir, "config", "--global", "user.email", name+"@test.com")
	// Never fall back to git-lfs-authenticate and HTTP.
	u.git(t, dir, "config", "--global", "lfs.sshtransfer", "always")
	// Clones then fetch the LFS content too.
	u.git(t, dir, "lfs", "install", "--skip-repo")
	return u
}

func (u *lfsSSHUser) run(dir string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, u.env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// git runs a git command that must succeed and returns its output.
func (u *lfsSSHUser) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	stdout, stderr, err := u.run(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s%s", args, err, stdout, stderr)
	}
	return stdout
}

// refused runs a git command that the server must refuse for lack of access.
func (u *lfsSSHUser) refused(t *testing.T, dir string, args ...string) {
	t.Helper()
	stdout, stderr, err := u.run(dir, args...)
	if err == nil {
		t.Errorf("git %v succeeded, want it refused\n%s%s", args, stdout, stderr)
		return
	}
	t.Logf("git %v: %v\n%s%s", args, err, stdout, stderr)
}

// locks returns the paths that the server lists as locked.
func (u *lfsSSHUser) locks(t *testing.T, dir string) []string {
	t.Helper()
	out := u.git(t, dir, "lfs", "locks", "--json")
	var locks []struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(out), &locks); err != nil {
		t.Fatalf("git lfs locks: %v\n%s", err, out)
	}
	paths := []string{}
	for _, l := range locks {
		paths = append(paths, l.Path)
	}
	return paths
}

// transfer opens a git-lfs-transfer session for operation, sends the request
// and returns everything the server answered.
func (u *lfsSSHUser) transfer(t *testing.T, d *harness.Daemon, repo, operation, request string) string {
	t.Helper()
	cmd := exec.Command("ssh", "-i", u.keyPath, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"-p", sshPort(d.SSHAddr), "127.0.0.1", "git-lfs-transfer", repo, operation)
	cmd.Env = u.env
	cmd.Stdin = strings.NewReader(request)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("git-lfs-transfer %s %s: %v\n%s%s", repo, operation, err, out.String(), errOut.String())
	}
	return out.String()
}

const (
	pktFlush = "0000"
	pktDelim = "0001"
)

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

func randomLFSContent(t *testing.T) (content []byte, oid string) {
	t.Helper()
	content = make([]byte, 1024)
	if _, err := rand.Read(content); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return content, hex.EncodeToString(sum[:])
}

// lfsStored reports whether the daemon has stored the object, in any repo.
func lfsStored(t *testing.T, d *harness.Daemon, oid string) bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(d.DataDir, "lfs", "*", "objects", oid[:2], oid[2:4], oid))
	if err != nil {
		t.Fatal(err)
	}
	return len(files) > 0
}

// Git LFS works over SSH alone: objects and locks go through git-lfs-transfer,
// and a user with read access can fetch but not upload or lock.
func TestLFSOverSSH(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_LFS_SSH_ENABLED=true",
		"COMBINE_BOOTSTRAP_ADMINS=kazw",
		// LFS links over HTTP lead nowhere, so only SSH can work.
		"COMBINE_HTTP_PUBLIC_URL=http://127.0.0.1:1",
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("daemon stderr:\n%s", d.Log(t))
		}
	})
	admin := d.APIClient(t, "kazw")
	admin.CreateRepo(t, "app", false)
	if got := status(t, admin, "PUT", "/api/v1/policy", policyDoc(
		map[string]any{"repo": "app", "principals": []string{"writer", "second"}, "capabilities": []string{"repo:read", "repo:write"}},
		map[string]any{"repo": "app", "principals": []string{"reader"}, "capabilities": []string{"repo:read"}},
		map[string]any{"repo": "*", "principals": []string{"writer", "second", "reader"}, "capabilities": []string{"key:manage"}},
	)); got != http.StatusOK {
		t.Fatalf("policy import = %d", got)
	}
	writer, reader := newLFSSSHUser(t, d, "writer"), newLFSSSHUser(t, d, "reader")
	second := newLFSSSHUser(t, d, "second")
	url := fmt.Sprintf("ssh://127.0.0.1:%s/app", sshPort(d.SSHAddr))

	commit := func(u *lfsSSHUser, dir, name string, content []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
		u.git(t, dir, "add", ".")
		u.git(t, dir, "commit", "-m", "add "+name)
	}
	clone := func(u *lfsSSHUser) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "clone")
		u.git(t, t.TempDir(), "clone", url, dir)
		return dir
	}

	// Push, with the lock check of git-lfs on.
	work := t.TempDir()
	writer.git(t, work, "init", "-b", "main")
	writer.git(t, work, "lfs", "install", "--local")
	writer.git(t, work, "config", "lfs.locksverify", "true")
	writer.git(t, work, "lfs", "track", "*.bin")
	content, oid := randomLFSContent(t)
	commit(writer, work, "data.bin", content)
	writer.git(t, work, "remote", "add", "origin", url)
	writer.git(t, work, "push", "origin", "main")
	if !lfsStored(t, d, oid) {
		t.Fatal("the pushed object is not in the LFS storage")
	}

	// Clone. Read access is enough.
	var readerClone string
	for name, u := range map[string]*lfsSSHUser{"writer": writer, "reader": reader} {
		dir := clone(u)
		if u == reader {
			readerClone = dir
		}
		got, err := os.ReadFile(filepath.Join(dir, "data.bin"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, content) {
			t.Errorf("%s: cloned data.bin (%d bytes) differs from the pushed one", name, len(got))
		}
	}

	// Lock and unlock.
	writer.git(t, work, "lfs", "lock", "data.bin")
	if got := writer.locks(t, work); len(got) != 1 || got[0] != "data.bin" {
		t.Errorf("locks after lock = %v, want data.bin", got)
	}
	writer.git(t, work, "lfs", "unlock", "data.bin")
	if got := writer.locks(t, work); len(got) != 0 {
		t.Errorf("locks after unlock = %v, want none", got)
	}

	// The git-lfs client asks for an upload session, which needs write access.
	refusedContent, refusedOID := randomLFSContent(t)
	commit(reader, readerClone, "refused.bin", refusedContent)
	reader.refused(t, readerClone, "lfs", "push", "origin", "main")
	reader.refused(t, readerClone, "lfs", "lock", "data.bin")

	// A client can also send the same commands in a download session, which
	// read access opens.
	upload := pkt("put-object "+refusedOID+"\n") + pkt(fmt.Sprintf("size=%d\n", len(refusedContent))) +
		pktDelim + pkt(string(refusedContent)) + pktFlush
	lock := pkt("lock\n") + pkt("path=data.bin\n") + pkt("refname=refs/heads/main\n") + pktFlush
	quit := pkt("quit\n") + pktFlush
	for name, request := range map[string]string{"upload": upload, "lock": lock} {
		if out := reader.transfer(t, d, "app", "download", request+quit); !strings.Contains(out, "status 403") {
			t.Errorf("%s with read access in a download session: %q, want status 403", name, out)
		}
	}
	if lfsStored(t, d, refusedOID) {
		t.Error("an upload with read access was stored")
	}
	if got := writer.locks(t, work); len(got) != 0 {
		t.Errorf("locks with read access = %v, want none", got)
	}

	// The same requests work with write access, so access is why they failed.
	if out := writer.transfer(t, d, "app", "upload", upload+lock+quit); !strings.Contains(out, "status 201") {
		t.Errorf("upload and lock with write access: %q, want status 201", out)
	}
	if !lfsStored(t, d, refusedOID) {
		t.Error("the upload with write access was not stored")
	}
	if got := writer.locks(t, work); len(got) != 1 || got[0] != "data.bin" {
		t.Errorf("locks with write access = %v, want data.bin", got)
	}

	// A second writer sees who holds the lock, and can't remove it.
	secondClone := clone(second)
	if out := second.transfer(t, d, "app", "upload", lock+quit); !strings.Contains(out, "status 409") ||
		!strings.Contains(out, "path=data.bin") || !strings.Contains(out, "ownername=writer") || !strings.Contains(out, "locked-at=") {
		t.Errorf("lock held by another user: %q, want status 409 with the lock of writer", out)
	}
	second.refused(t, secondClone, "lfs", "lock", "data.bin")
	var verified struct {
		Ours, Theirs []struct {
			ID    string `json:"id"`
			Owner struct {
				Name string `json:"name"`
			} `json:"owner"`
		}
	}
	out := second.git(t, secondClone, "lfs", "locks", "--verify", "--json")
	if err := json.Unmarshal([]byte(out), &verified); err != nil {
		t.Fatalf("git lfs locks --verify: %v\n%s", err, out)
	}
	if len(verified.Ours) != 0 || len(verified.Theirs) != 1 || verified.Theirs[0].Owner.Name != "writer" {
		t.Fatalf("locks seen by the second writer: %s, want one of writer", out)
	}
	unlock := pkt("unlock "+verified.Theirs[0].ID+"\n") + pktFlush
	if out := second.transfer(t, d, "app", "upload", unlock+quit); !strings.Contains(out, "status 403") {
		t.Errorf("unlock by the second writer: %q, want status 403", out)
	}
	second.refused(t, secondClone, "lfs", "unlock", "data.bin")
	second.refused(t, secondClone, "lfs", "unlock", "--force", "data.bin")
	if got := writer.locks(t, work); len(got) != 1 || got[0] != "data.bin" {
		t.Errorf("locks after the second writer tried to unlock = %v, want data.bin", got)
	}
	writer.git(t, work, "lfs", "unlock", "data.bin")
	second.git(t, secondClone, "lfs", "lock", "data.bin")
}
