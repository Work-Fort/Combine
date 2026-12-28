package ssh

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"charm.land/log/v2"
	gossh "golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/sshkeys"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
	"github.com/Work-Fort/Combine/tests/testports"
)

func generateECDSAP384Signer(t *testing.T) (gossh.Signer, []byte) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	pemBlock, err := gossh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal P-384 private key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("signer from P-384 key: %v", err)
	}
	return signer, pem.EncodeToMemory(pemBlock)
}

func signUserCert(t *testing.T, caSigner gossh.Signer, pub gossh.PublicKey, principal string, validAfter, validBefore time.Time) gossh.Signer {
	t.Helper()
	userKey, userPEM := generateECDSAP384Signer(t)
	_ = userPEM
	if pub != nil {
		// Use caller-supplied key? We construct a signer only when pub == userKey.PublicKey(),
		// so callers pass nil and receive the newly generated certified signer.
		t.Fatal("signUserCert expects pub == nil")
	}
	cert := &gossh.Certificate{
		Key:             userKey.PublicKey(),
		Serial:          1,
		CertType:        gossh.UserCert,
		KeyId:           principal,
		ValidPrincipals: []string{principal},
		ValidAfter:      uint64(validAfter.Unix()),
		ValidBefore:     uint64(validBefore.Unix()),
	}
	if err := cert.SignCert(rand.Reader, caSigner); err != nil {
		t.Fatalf("SignCert: %v", err)
	}
	certSigner, err := gossh.NewCertSigner(cert, userKey)
	if err != nil {
		t.Fatalf("NewCertSigner: %v", err)
	}
	return certSigner
}

func TestSSHServer_PQKEX_P384_And_UserCAHotReload(t *testing.T) {
	ctx := context.Background()
	dp := t.TempDir()

	store, err := infra.Open(filepath.Join(dp, "test.db"))
	if err != nil {
		t.Fatalf("infra.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Create P-384 host key and client key before NewSSHServer so wish loads P-384 host key.
	sshDir := filepath.Join(dp, "ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatalf("mkdir ssh: %v", err)
	}
	_, hostKeyPEM := generateECDSAP384Signer(t)
	hostKeyPath := filepath.Join(sshDir, "combine_host_p384")
	if err := os.WriteFile(hostKeyPath, hostKeyPEM, 0o600); err != nil {
		t.Fatalf("write host key: %v", err)
	}

	ca1Signer, _ := generateECDSAP384Signer(t)
	ca2Signer, _ := generateECDSAP384Signer(t)
	untrustedCASigner, _ := generateECDSAP384Signer(t)

	userCAPath := filepath.Join(dp, "ssh_user_ca.pub")
	if err := os.WriteFile(userCAPath, gossh.MarshalAuthorizedKey(ca1Signer.PublicKey()), 0o644); err != nil {
		t.Fatalf("write user CA: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataPath = dp
	cfg.SSH.KeyPath = hostKeyPath
	cfg.SSH.ClientKeyPath = filepath.Join(sshDir, "combine_client_ed25519")
	cfg.SSH.UserCA = userCAPath

	logger := log.Default()
	be := backend.New(ctx, store, backend.BackendConfig{
		Ports: testports.New(dp),
	}, logger)

	ctx = config.WithContext(ctx, cfg)
	ctx = domain.WithStoreContext(ctx, store)
	ctx = backend.WithContext(ctx, be)
	ctx = log.WithContext(ctx, logger)

	userCA, err := sshkeys.NewUserCAs(userCAPath)
	if err != nil {
		t.Fatalf("NewUserCAs: %v", err)
	}
	srv, err := NewSSHServer(ctx, userCA)
	if err != nil {
		t.Fatalf("NewSSHServer: %v", err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Logf("ssh serve: %v", err)
		}
	}()
	// Logging after the test has ended would panic.
	t.Cleanup(func() { _ = srv.Close(); <-served })

	addr := ln.Addr().String()

	// 1. P-384 user key + mlkem768x25519-sha256 PQ KEX against P-384 host key.
	p384UserSigner, _ := generateECDSAP384Signer(t)
	userIdent, err := store.UpsertIdentity(ctx, "p384-user-1", "p384user", "P384 User", domain.IdentityTypeUser)
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}
	if err := store.AddIdentityPublicKey(ctx, userIdent.ID, sshkey.From(p384UserSigner.PublicKey()), domain.Principal{}); err != nil {
		t.Fatalf("AddIdentityPublicKey: %v", err)
	}

	dialWithSigner := func(signer gossh.Signer) error {
		clientCfg := &gossh.ClientConfig{
			User:            "git",
			Auth:            []gossh.AuthMethod{gossh.PublicKeys(signer)},
			HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec
			HostKeyAlgorithms: []string{
				gossh.KeyAlgoECDSA384,
			},
			Config: gossh.Config{
				KeyExchanges: []string{gossh.KeyExchangeMLKEM768X25519},
			},
			Timeout: 5 * time.Second,
		}
		client, err := gossh.Dial("tcp", addr, clientCfg)
		if err != nil {
			return err
		}
		defer client.Close()
		sess, err := client.NewSession()
		if err != nil {
			return err
		}
		defer sess.Close()
		_, err = sess.CombinedOutput("")
		return err
	}

	if err := dialWithSigner(p384UserSigner); err != nil {
		t.Fatalf("PQ KEX + P-384 handshake failed: %v", err)
	}

	// 2. OpenSSH user certificate signed by CA1 -> auto-provisions "agent-alpha".
	now := time.Now()
	ca1CertSigner := signUserCert(t, ca1Signer, nil, "agent-alpha", now.Add(-time.Minute), now.Add(time.Hour))
	if err := dialWithSigner(ca1CertSigner); err != nil {
		t.Fatalf("CA1 user cert handshake failed: %v", err)
	}
	provisioned, err := store.GetIdentityByUsername(ctx, "agent-alpha")
	if err != nil || provisioned.Username != "agent-alpha" {
		t.Fatalf("expected agent-alpha to be provisioned, got ident=%+v err=%v", provisioned, err)
	}

	// 3. Untrusted CA cert and expired CA1 cert are rejected.
	untrustedSigner := signUserCert(t, untrustedCASigner, nil, "agent-evil", now.Add(-time.Minute), now.Add(time.Hour))
	if err := dialWithSigner(untrustedSigner); err == nil {
		t.Fatal("expected untrusted CA cert to fail authentication")
	}

	expiredSigner := signUserCert(t, ca1Signer, nil, "agent-alpha", now.Add(-2*time.Hour), now.Add(-time.Hour))
	if err := dialWithSigner(expiredSigner); err == nil {
		t.Fatal("expected expired user cert to fail authentication")
	}

	// 4. Append CA2 to userCAPath without restarting server -> CA2 cert succeeds.
	ca2CertSigner := signUserCert(t, ca2Signer, nil, "agent-beta", now.Add(-time.Minute), now.Add(time.Hour))
	if err := dialWithSigner(ca2CertSigner); err == nil {
		t.Fatal("expected CA2 cert to fail before CA2 added")
	}

	combinedCA := append(gossh.MarshalAuthorizedKey(ca1Signer.PublicKey()), gossh.MarshalAuthorizedKey(ca2Signer.PublicKey())...)
	if err := os.WriteFile(userCAPath, combinedCA, 0o644); err != nil {
		t.Fatalf("append CA2: %v", err)
	}
	if err := dialWithSigner(ca2CertSigner); err != nil {
		t.Fatalf("CA2 user cert after hot-reload failed: %v", err)
	}
	provisioned2, err := store.GetIdentityByUsername(ctx, "agent-beta")
	if err != nil || provisioned2.Username != "agent-beta" {
		t.Fatalf("expected agent-beta to be provisioned after CA reload, got ident=%+v err=%v", provisioned2, err)
	}
}
