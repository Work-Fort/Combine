package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/certexpiry"
	"github.com/Work-Fort/Combine/internal/infra/clienttls"
)

type testCA struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	pemCert []byte
}

func newTestCA(t *testing.T, cn string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA cert: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return &testCA{cert: cert, key: key, pemCert: pemBytes}
}

func (ca *testCA) issueLeaf(t *testing.T, dir, prefix, cn string, dnsNames []string, ips []net.IP, eku []x509.ExtKeyUsage) (certPath, keyPath string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate leaf key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  eku,
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal leaf key: %v", err)
	}
	certPath = filepath.Join(dir, prefix+".crt")
	keyPath = filepath.Join(dir, prefix+".key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

func TestMTLSReloader_TLS13_MultiRootHotReloadAndIdentity(t *testing.T) {
	dir := t.TempDir()
	caA := newTestCA(t, "Root CA A")
	caB := newTestCA(t, "Root CA B")

	srvCert, srvKey := caA.issueLeaf(t, dir, "server", "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	clientACert, clientAKey := caA.issueLeaf(t, dir, "client-a", "ignored-cn", []string{"agent-alpha.agents.example"}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	clientBCert, clientBKey := caB.issueLeaf(t, dir, "client-b", "agent-beta", nil, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})

	caBundlePath := filepath.Join(dir, "ca-bundle.pem")
	if err := os.WriteFile(caBundlePath, caA.pemCert, 0o644); err != nil {
		t.Fatalf("write initial CA bundle: %v", err)
	}

	reloader, err := NewMTLSReloader(MTLSConfig{
		CertFile:     srvCert,
		KeyFile:      srvKey,
		ClientCAFile: caBundlePath,
		SANSuffix:    ".agents.example",
	})
	if err != nil {
		t.Fatalf("NewMTLSReloader: %v", err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := callerOf(r.TLS, ".agents.example")
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		if r.TLS.Version != tls.VersionTLS13 {
			http.Error(w, "expected TLS 1.3", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(id.CanonicalName()))
	}))
	srv.TLS = reloader.TLSConfig()
	srv.Listener = certexpiry.Listener(srv.Listener)
	srv.StartTLS()
	defer srv.Close()

	// Client A (Root A, DNS SAN) succeeds.
	cliA, err := clienttls.NewMTLSHTTPClient(clientACert, clientAKey, caBundlePath, 5*time.Second)
	if err != nil {
		t.Fatalf("NewMTLSHTTPClient A: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := cliA.Do(req)
	if err != nil {
		t.Fatalf("client A request: %v", err)
	}
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || buf.String() != "agent-alpha" {
		t.Fatalf("client A got status=%d body=%q, want 200 agent-alpha", resp.StatusCode, buf.String())
	}

	// Client B (Root B) fails before CA B is added.
	cliB, err := clienttls.NewMTLSHTTPClient(clientBCert, clientBKey, caBundlePath, 5*time.Second)
	if err != nil {
		t.Fatalf("NewMTLSHTTPClient B: %v", err)
	}
	reqB1, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if respB1, err := cliB.Do(reqB1); err == nil {
		_ = respB1.Body.Close()
		t.Fatal("expected client B to fail TLS handshake before CA B added")
	}

	// Hot-swap CA bundle to concatenated Root A + Root B without restarting server.
	combined := append(append([]byte{}, caA.pemCert...), caB.pemCert...)
	if err := os.WriteFile(caBundlePath, combined, 0o644); err != nil {
		t.Fatalf("write combined CA bundle: %v", err)
	}

	// Client B now passes TLS verification (fails SAN check on ".agents.example" since it only has CN, verifying dual-root CA reload!).
	reqB2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	respB2, err := cliB.Do(reqB2)
	if err != nil {
		t.Fatalf("client B after CA bundle reload: %v", err)
	}
	_ = respB2.Body.Close()
	if respB2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("client B status = %d, want 401 (missing DNS SAN)", respB2.StatusCode)
	}

	// Verify the CN fallback when sanSuffix is empty.
	idFallback, err := callerOf(respB2.TLS, "")
	_ = idFallback
	// Test CN fallback directly on a server with empty suffix:
	srvCN := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := callerOf(r.TLS, "")
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(id.CanonicalName()))
	}))
	srvCN.TLS = reloader.TLSConfig()
	srvCN.Listener = certexpiry.Listener(srvCN.Listener)
	srvCN.StartTLS()
	defer srvCN.Close()

	reqCN, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srvCN.URL, nil)
	respCN, err := cliB.Do(reqCN)
	if err != nil {
		t.Fatalf("client B CN fallback: %v", err)
	}
	var cnBuf bytes.Buffer
	_, _ = cnBuf.ReadFrom(respCN.Body)
	_ = respCN.Body.Close()
	if respCN.StatusCode != http.StatusOK || cnBuf.String() != "agent-beta" {
		t.Fatalf("CN fallback got status=%d body=%q, want 200 agent-beta", respCN.StatusCode, cnBuf.String())
	}
}

func TestNewHTTPClient_DynamicCABundleReload(t *testing.T) {
	dir := t.TempDir()
	caA := newTestCA(t, "OIDC Root A")
	caB := newTestCA(t, "OIDC Root B")

	srvCert, srvKey := caB.issueLeaf(t, dir, "idp", "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	caPath := filepath.Join(dir, "oidc-ca.pem")
	if err := os.WriteFile(caPath, caA.pemCert, 0o644); err != nil {
		t.Fatalf("write initial CA: %v", err)
	}

	kp, err := tls.LoadX509KeyPair(srvCert, srvKey)
	if err != nil {
		t.Fatalf("load server keypair: %v", err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{kp}}
	srv.StartTLS()
	defer srv.Close()

	client, err := clienttls.NewHTTPClient(caPath, 5*time.Second)
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}

	req1, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if resp, err := client.Do(req1); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected dial to fail before Root B added to CA bundle")
	}

	combined := append(append([]byte{}, caA.pemCert...), caB.pemCert...)
	if err := os.WriteFile(caPath, combined, 0o644); err != nil {
		t.Fatalf("write combined CA: %v", err)
	}

	req2, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("expected dial to succeed after CA bundle reload: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp2.StatusCode)
	}
}

// callerOf does what the mTLS listener does with a connection.
func callerOf(state *tls.ConnectionState, sanSuffix string) (domain.Caller, error) {
	if state == nil || len(state.VerifiedChains) == 0 {
		return domain.Caller{}, errors.New("client certificate required")
	}
	return domain.CertificateCaller(state.VerifiedChains[0][0], sanSuffix)
}
