package ssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/git-lfs-transfer/transfer"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
	"github.com/Work-Fort/Combine/tests/testports"
)

// lineWriter passes on the lines of the access log.
type lineWriter chan string

func (w lineWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "repository access") {
		w <- string(p)
	}
	return len(p), nil
}

// Every Git and LFS command leaves one line, refused or not.
func TestAccessLogSSH(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := infra.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	be := backend.New(ctx, store, backend.BackendConfig{Ports: testports.New(dir)}, log.Default())
	ada, err := store.UpsertIdentity(ctx, "id-ada", "ada", "Ada", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	signer := func() gossh.Signer {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		s, err := gossh.NewSignerFromKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	adaKey, strangerKey := signer(), signer()
	if err := store.AddIdentityPublicKey(ctx, ada.ID, sshkey.From(adaKey.PublicKey()), domain.Principal{}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.CreateRepository(ctx, "secret", ada, domain.RepoOptions{Private: true}); err != nil {
		t.Fatal(err)
	}

	// Git's answer to a push needs a branch.
	repoDir := filepath.Join(dir, "repos", "secret.git")
	runGit := func(args ...string) string {
		args = append([]string{"-C", repoDir, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)
		out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	tree := runGit("hash-object", "-t", "tree", "-w", "/dev/null")
	runGit("update-ref", "refs/heads/main", runGit("commit-tree", "-m", "first", tree))

	cfg := config.DefaultConfig()
	cfg.DataPath = dir
	cfg.LFS.Enabled, cfg.LFS.SSHEnabled = true, true
	cfg.SSH.KeyPath = filepath.Join(dir, "host")
	cfg.SSH.ClientKeyPath = filepath.Join(dir, "client")
	lines := make(lineWriter, 10)
	logger := log.New(lines)
	logger.SetFormatter(log.JSONFormatter)
	sctx := config.WithContext(context.WithoutCancel(ctx), cfg)
	sctx = log.WithContext(backend.WithContext(domain.WithStoreContext(sctx, store), be), logger)
	srv, err := NewSSHServer(sctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var served sync.WaitGroup
	served.Go(func() { _ = srv.Serve(ln) })
	t.Cleanup(func() { _ = srv.Close(); served.Wait() })

	dial := func(auth gossh.AuthMethod) *gossh.Client {
		c, err := gossh.Dial("tcp", ln.Addr().String(), &gossh.ClientConfig{
			User: "git", Auth: []gossh.AuthMethod{auth}, Timeout: 5 * time.Second,
			HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	// Ada's commands share one connection.
	owner, stranger := dial(gossh.PublicKeys(adaKey)), dial(gossh.PublicKeys(strangerKey))
	anonymous := dial(gossh.KeyboardInteractive(func(string, string, []string, []bool) ([]string, error) { return nil, nil }))

	const content = "some content"
	missing := strings.Repeat("0", 64)
	pkt := func(write func(p *transfer.Pktline) error) string {
		var b bytes.Buffer
		if err := write(transfer.NewPktline(nil, &b, nil)); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	get := func(oid string) string {
		return pkt(func(p *transfer.Pktline) error {
			if err := p.WritePacketText("get-object " + oid); err != nil {
				return err
			}
			return p.WriteFlush()
		})
	}
	put := pkt(func(p *transfer.Pktline) error {
		if err := p.WritePacketText("put-object " + missing); err != nil {
			return err
		}
		if err := p.WritePacketText(fmt.Sprintf("size=%d", len(content))); err != nil {
			return err
		}
		if err := p.WriteDelim(); err != nil {
			return err
		}
		if err := p.WritePacket([]byte(content)); err != nil {
			return err
		}
		return p.WriteFlush()
	})
	strangerFP := gossh.FingerprintSHA256(strangerKey.PublicKey())

	for _, c := range []struct {
		name            string
		client          *gossh.Client
		command, stdin  string
		user, operation string
		repo, result    string
		key, objects    any
		refused         []any
	}{
		{"fetch", owner, "git-upload-pack 'secret.git'", "0000", "ada", "fetch", "secret", "ok", nil, nil, nil},
		{"option first", owner, "-h=false git-upload-pack secret", "0000", "ada", "fetch", "secret", "ok", nil, nil, nil},
		{"push", owner, "git-receive-pack secret", "0000", "ada", "push", "secret", "ok", nil, nil, nil},
		{"LFS token", owner, "git-lfs-authenticate secret download", "", "ada", "lfs-authenticate-download", "secret", "ok", nil, nil, nil},
		{"unknown direction", owner, "git-lfs-authenticate secret sideways", "", "ada", "lfs-authenticate", "secret", "refused", nil, nil, nil},
		{"bad object IDs", owner, "git-lfs-transfer secret download", get("../../x") + get(missing), "ada", "lfs-transfer-download", "secret", "refused", nil, 2., []any{"../../x", missing}},
		{"upload in a download session", owner, "git-lfs-transfer secret download", put, "ada", "lfs-transfer-upload", "secret", "refused", nil, 1., []any{missing}},
		{"stranger", stranger, "git-upload-pack secret", "", "", "fetch", "secret", "refused", strangerFP, nil, nil},
		{"anonymous push", anonymous, "git-receive-pack secret", "", "", "push", "secret", "refused", nil, nil, nil},
		{"no repository", owner, "git-upload-pack", "", "ada", "fetch", "", "refused", nil, nil, nil},
	} {
		sess, err := c.client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		sess.Stdin = strings.NewReader(c.stdin)
		out, _ := sess.CombinedOutput(c.command)

		var text string
		select {
		case text = <-lines:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: no line, answer %q", c.name, out)
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("%s: %q: %v", c.name, text, err)
		}
		want := map[string]any{
			"user": c.user, "repo": c.repo, "operation": c.operation, "result": c.result, "transport": "ssh",
			"client": c.client.LocalAddr().String(), "key": c.key, "objects": c.objects,
		}
		for k, v := range want {
			if line[k] != v {
				t.Errorf("%s: %s = %v, want %v (answer %q)", c.name, k, line[k], v, out)
			}
		}
		if got, _ := line["refused_ids"].([]any); fmt.Sprint(got) != fmt.Sprint(c.refused) {
			t.Errorf("%s: refused %v, want %v", c.name, got, c.refused)
		}
		if strings.Contains(text, "Bearer") || strings.Contains(text, content) {
			t.Errorf("%s: the line has a token or content: %s", c.name, text)
		}
	}
	if len(lines) > 0 {
		t.Errorf("more than one line for a command: %s", <-lines)
	}
}
