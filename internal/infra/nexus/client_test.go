package nexus

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const name = "nexus.example.test"

func selfSigned(t *testing.T, dir, name string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	for path, block := range map[string]*pem.Block{certFile: {Type: "CERTIFICATE", Bytes: der}, keyFile: {Type: "PRIVATE KEY", Bytes: keyDER}} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certFile, keyFile
}

func TestBuildJob(t *testing.T) {
	dir := t.TempDir()
	srvCert, srvKey := selfSigned(t, dir, name)
	cliCert, cliKey := selfSigned(t, dir, "combine")
	pair, err := tls.LoadX509KeyPair(srvCert, srvKey)
	if err != nil {
		t.Fatal(err)
	}
	clientPEM, err := os.ReadFile(cliCert)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(clientPEM)

	status, body, path := 200, "", ""
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	// The URL has an address that the certificate doesn't: only the name counts.
	c, err := New(Config{Authorities: map[string]string{name: srv.URL + "/", "other.example.test": srv.URL}, CertFile: cliCert, KeyFile: cliKey, CACertFile: srvCert})
	if err != nil {
		t.Fatal(err)
	}
	body = `{"id":"job/1","attempt":2,"state":"done","owner":"anybody","resolved_source_commit":"abc","sink_receipt":{"type":"oci-image","digest":"d",
		"oci_image":{"registry_id":"f","namespace_id":"n","image_repo_id":"i","output_key":"o","media_type":"m","manifest_digest":"sha256:d"}}}`
	job, err := c.BuildJob(t.Context(), name, "job/1")
	if err != nil {
		t.Fatal(err)
	}
	want := domain.BuildSinkImage{Target: domain.ImageTarget{FactoryID: "f", NamespaceID: "n", ImageRepoID: "i"}, OutputKey: "o", MediaType: "m", ManifestDigest: "sha256:d"}
	if job.ID != "job/1" || job.Attempt != 2 || job.State != "done" || job.ResolvedSourceCommit != "abc" || job.Sink.Type != "oci-image" || job.Sink.Digest != "d" || *job.Sink.Image != want {
		t.Errorf("job = %+v, sink %+v", job, job.Sink)
	}
	if path != "/v1/jobs/job%2F1" {
		t.Errorf("path = %s", path)
	}

	path = ""
	if _, err := c.BuildJob(t.Context(), "other.example.test", "j"); !errors.Is(err, domain.ErrNexusIdentity) {
		t.Errorf("another identity = %v", err)
	}
	if _, err := c.BuildJob(t.Context(), "unknown.example.test", "j"); !errors.Is(err, domain.ErrNexusNotConfigured) {
		t.Errorf("unknown = %v", err)
	}
	if path != "" {
		t.Errorf("a request reached %s", path)
	}
	status = 404
	if _, err := c.BuildJob(t.Context(), name, "j"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("404 = %v", err)
	}
	for _, status = range []int{302, 403, 500} {
		if _, err := c.BuildJob(t.Context(), name, "j"); err == nil || errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%d = %v", status, err)
		}
	}
	if path != "/v1/jobs/j" {
		t.Errorf("followed a redirect to %s", path)
	}
	status, body = 200, "<html>"
	if _, err := c.BuildJob(t.Context(), name, "j"); err == nil {
		t.Error("malformed answer accepted")
	}
}

func TestNewChecksConfig(t *testing.T) {
	if _, err := New(Config{}); err != nil {
		t.Errorf("without a Nexus: %v", err)
	}
	for _, u := range []string{"http://nexus.example.test", "https://", "https://u:p@nexus.example.test", "https://nexus.example.test?x=1"} {
		if _, err := New(Config{Authorities: map[string]string{name: u}, CertFile: "c", KeyFile: "k"}); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	if _, err := New(Config{Authorities: map[string]string{name: "https://nexus.example.test"}}); err == nil {
		t.Error("accepted without a client certificate")
	}
}
