package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
	"github.com/Work-Fort/Combine/tests/testports"
)

// A client can offer any public key without owning it. Only the key it signs with
// may decide who it is.
func TestOfferedKeyIsNotAnIdentity(t *testing.T) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("needs the OpenSSH client")
	}
	ctx := t.Context()
	dir := t.TempDir()
	store, err := infra.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	be := backend.New(ctx, store, backend.BackendConfig{Ports: testports.New(dir)}, log.Default())

	// key writes a key pair, the private half only if own is set.
	key := func(name string, own bool) string {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		sshPub, err := gossh.NewPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		block, err := gossh.MarshalPrivateKey(priv, "")
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file+".pub", gossh.MarshalAuthorizedKey(sshPub), 0o600); err != nil {
			t.Fatal(err)
		}
		if own {
			if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		id, err := store.UpsertIdentity(ctx, "id-"+name, name, name, domain.IdentityTypeUser)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AddIdentityPublicKey(ctx, id.ID, sshkey.From(sshPub), domain.Principal{}); err != nil {
			t.Fatal(err)
		}
		return file
	}
	victim, other := key("victim", false), key("other", true)

	victimID, err := store.GetIdentityByUsername(ctx, "victim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.CreateRepository(ctx, "secret", victimID, domain.RepoOptions{Private: true}); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.DataPath = dir
	cfg.SSH.KeyPath = filepath.Join(dir, "host")
	cfg.SSH.ClientKeyPath = filepath.Join(dir, "client")
	sctx := config.WithContext(context.WithoutCancel(ctx), cfg)
	sctx = log.WithContext(backend.WithContext(domain.WithStoreContext(sctx, store), be), log.Default())
	srv, err := NewSSHServer(sctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); <-served })
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	for name, keys := range map[string][]string{
		"then another key":          {victim, other},
		"then keyboard-interactive": {victim},
	} {
		args := []string{"-v", "-F", "/dev/null", "-p", port, "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "ConnectTimeout=5"}
		for _, k := range keys {
			args = append(args, "-o", "IdentityFile="+k)
		}
		out, err := exec.CommandContext(ctx, sshBin, append(args, "git@127.0.0.1", "git-upload-pack secret")...).CombinedOutput()
		log := string(out)
		if !strings.Contains(log, "Server accepts key: "+victim) || !strings.Contains(log, "Authenticated to") {
			t.Fatalf("%s: the attack did not run:\n%s", name, log)
		}
		if err == nil || strings.Contains(log, "refs/heads") || strings.Contains(log, "capabilities^{}") {
			t.Errorf("%s: opened the victim's private repository:\n%s", name, log)
		}
		t.Log(name, log[strings.LastIndex(log, "Sending command"):])
	}
}
