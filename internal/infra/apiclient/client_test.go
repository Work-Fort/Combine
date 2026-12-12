package apiclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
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
)

func clearClientEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"COMBINE_SERVER_URL",
		"COMBINE_URL",
		"COMBINE_CREDENTIALS_FILE",
		"COMBINE_TOKEN_FILE",
		"COMBINE_TOKEN",
		"COMBINE_CLIENT_CERT",
		"COMBINE_CLIENT_KEY",
		"COMBINE_CA_CERT",
	} {
		t.Setenv(k, "")
	}
}

func TestResolveTokenSources(t *testing.T) {
	dir := t.TempDir()

	credJSON := filepath.Join(dir, "creds.json")
	if err := os.WriteFile(credJSON, []byte(`{"token":"tok-from-json"}`), 0o600); err != nil {
		t.Fatalf("write creds.json: %v", err)
	}
	credAPIKey := filepath.Join(dir, "creds-apikey.json")
	if err := os.WriteFile(credAPIKey, []byte(`{"api_key":"cbk_from_json"}`), 0o600); err != nil {
		t.Fatalf("write creds-apikey.json: %v", err)
	}
	credRaw := filepath.Join(dir, "creds-raw")
	if err := os.WriteFile(credRaw, []byte("tok-raw\n"), 0o600); err != nil {
		t.Fatalf("write creds-raw: %v", err)
	}
	tokFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokFile, []byte("tok-from-file\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	t.Run("credentials-file JSON token", func(t *testing.T) {
		clearClientEnv(t)
		c, err := New(Config{CredentialsFile: credJSON})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.token != "tok-from-json" {
			t.Fatalf("token=%q, want tok-from-json", c.token)
		}
	})

	t.Run("credentials-file JSON api_key", func(t *testing.T) {
		clearClientEnv(t)
		c, err := New(Config{CredentialsFile: credAPIKey})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.token != "cbk_from_json" {
			t.Fatalf("token=%q, want cbk_from_json", c.token)
		}
	})

	t.Run("credentials-file raw", func(t *testing.T) {
		clearClientEnv(t)
		c, err := New(Config{CredentialsFile: credRaw})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.token != "tok-raw" {
			t.Fatalf("token=%q, want tok-raw", c.token)
		}
	})

	t.Run("token-file", func(t *testing.T) {
		clearClientEnv(t)
		c, err := New(Config{TokenFile: tokFile})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.token != "tok-from-file" {
			t.Fatalf("token=%q, want tok-from-file", c.token)
		}
	})

	t.Run("COMBINE_TOKEN env", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("COMBINE_TOKEN", "tok-from-env")
		c, err := New(Config{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.token != "tok-from-env" {
			t.Fatalf("token=%q, want tok-from-env", c.token)
		}
	})

	t.Run("missing auth errors", func(t *testing.T) {
		clearClientEnv(t)
		if _, err := New(Config{}); err == nil {
			t.Fatal("expected error when no credentials/mTLS configured")
		}
	})
}

func TestServerURLFallbackAndPrecedence(t *testing.T) {
	t.Run("COMBINE_URL fallback", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("COMBINE_URL", "https://alias.example.invalid:23233/")
		t.Setenv("COMBINE_TOKEN", "tok-alias")
		c, err := New(Config{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.baseURL != "https://alias.example.invalid:23233" {
			t.Fatalf("baseURL=%q, want https://alias.example.invalid:23233", c.baseURL)
		}
	})

	t.Run("COMBINE_SERVER_URL overrides COMBINE_URL", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("COMBINE_URL", "https://alias.example.invalid")
		t.Setenv("COMBINE_SERVER_URL", "https://primary.example.invalid/")
		t.Setenv("COMBINE_TOKEN", "tok-primary")
		c, err := New(Config{})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.baseURL != "https://primary.example.invalid" {
			t.Fatalf("baseURL=%q, want https://primary.example.invalid", c.baseURL)
		}
	})

	t.Run("explicit ServerURL flag overrides env", func(t *testing.T) {
		clearClientEnv(t)
		t.Setenv("COMBINE_URL", "https://alias.example.invalid")
		t.Setenv("COMBINE_SERVER_URL", "https://primary.example.invalid")
		t.Setenv("COMBINE_TOKEN", "tok-flag")
		c, err := New(Config{ServerURL: "https://flag.example.invalid/"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if c.baseURL != "https://flag.example.invalid" {
			t.Fatalf("baseURL=%q, want https://flag.example.invalid", c.baseURL)
		}
	})
}

func TestDoJSON_SuccessAndAPIError(t *testing.T) {
	clearClientEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer env-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"missing bearer"}`))
			return
		}
		if r.URL.Path == "/api/v1/repos/org/sub-repo" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"org/sub-repo"}`))
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"target branch moved concurrently"}`))
	}))
	defer srv.Close()

	t.Setenv("COMBINE_TOKEN", "env-secret")
	c, err := New(Config{ServerURL: srv.URL + "/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var out map[string]string
	if _, err := c.DoJSON(t.Context(), http.MethodGet, RepoPath("org/sub-repo.git"), nil, &out); err != nil {
		t.Fatalf("DoJSON success: %v", err)
	}
	if out["name"] != "org/sub-repo" {
		t.Fatalf("got name %q, want org/sub-repo", out["name"])
	}

	_, err = c.DoJSON(t.Context(), http.MethodPost, "/api/v1/repos/org/sub-repo/pulls/1/merge", map[string]string{}, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %v", err)
	}
	if apiErr.StatusCode != http.StatusConflict || apiErr.Message != "target branch moved concurrently" {
		t.Fatalf("unexpected APIError: %+v", apiErr)
	}
}

func TestMTLSClientHandshake(t *testing.T) {
	clearClientEnv(t)
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write CA pem: %v", err)
	}

	signLeaf := func(cn string, ips []net.IP, names []string, ku x509.ExtKeyUsage) (certPEM, keyPEM []byte) {
		k, genErr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if genErr != nil {
			t.Fatalf("gen leaf key: %v", genErr)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(time.Now().UnixNano()),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{ku},
			IPAddresses:  ips,
			DNSNames:     names,
		}
		der, certErr := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if certErr != nil {
			t.Fatalf("create leaf cert: %v", certErr)
		}
		kDER, marshErr := x509.MarshalECPrivateKey(k)
		if marshErr != nil {
			t.Fatalf("marshal leaf key: %v", marshErr)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kDER})
	}

	srvCertPEM, srvKeyPEM := signLeaf("localhost", []net.IP{net.ParseIP("127.0.0.1")}, []string{"localhost"}, x509.ExtKeyUsageServerAuth)
	cliCertPEM, cliKeyPEM := signLeaf("agent-test", nil, []string{"agent-test"}, x509.ExtKeyUsageClientAuth)

	cliCertFile := filepath.Join(dir, "client.crt")
	cliKeyFile := filepath.Join(dir, "client.key")
	if err := os.WriteFile(cliCertFile, cliCertPEM, 0o600); err != nil {
		t.Fatalf("write client cert: %v", err)
	}
	if err := os.WriteFile(cliKeyFile, cliKeyPEM, 0o600); err != nil {
		t.Fatalf("write client key: %v", err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	srvPair, err := tls.X509KeyPair(srvCertPEM, srvKeyPEM)
	if err != nil {
		t.Fatalf("server X509KeyPair: %v", err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.VerifiedChains) == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"peer": r.TLS.VerifiedChains[0][0].Subject.CommonName})
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{srvPair},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	defer srv.Close()

	c, err := New(Config{
		ServerURL:  srv.URL,
		ClientCert: cliCertFile,
		ClientKey:  cliKeyFile,
		CACert:     caFile,
	})
	if err != nil {
		t.Fatalf("New mTLS client: %v", err)
	}

	var resp map[string]string
	if _, err := c.DoJSON(t.Context(), http.MethodGet, "/api/v1/repos", nil, &resp); err != nil {
		t.Fatalf("mTLS DoJSON: %v", err)
	}
	if resp["peer"] != "agent-test" {
		t.Fatalf("peer=%q, want agent-test", resp["peer"])
	}
}
