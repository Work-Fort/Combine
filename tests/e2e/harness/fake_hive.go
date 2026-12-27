package harness

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// CA issues certificates for mTLS tests.
type CA struct {
	File string
	dir  string
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// NewCA creates a throwaway CA.
func NewCA(t *testing.T) *CA {
	t.Helper()
	ca := &CA{dir: t.TempDir()}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	ca.File, _ = ca.write(t, "ca", tmpl, nil)
	return ca
}

// Issue writes a certificate for name, valid for 127.0.0.1.
func (ca *CA) Issue(t *testing.T, name string) (certFile, keyFile string) {
	t.Helper()
	return ca.issue(t, &x509.Certificate{
		Subject:     pkix.Name{CommonName: name},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	})
}

// IssueServer writes a server certificate for host, a name or IP address.
func (ca *CA) IssueServer(t *testing.T, host string) (certFile, keyFile string) {
	t.Helper()
	tmpl := &x509.Certificate{Subject: pkix.Name{CommonName: host}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	return ca.issue(t, tmpl)
}

// issue writes a certificate made from tmpl, in files named after its subject.
func (ca *CA) issue(t *testing.T, tmpl *x509.Certificate) (certFile, keyFile string) {
	t.Helper()
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl.SerialNumber, tmpl.KeyUsage = serial, x509.KeyUsageDigitalSignature
	tmpl.NotBefore, tmpl.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	return ca.write(t, tmpl.Subject.CommonName, tmpl, ca.cert)
}

// write signs tmpl with the CA, or with itself when parent is nil.
func (ca *CA) write(t *testing.T, name string, tmpl, parent *x509.Certificate) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer := ca.key
	if parent == nil {
		parent, signer = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	if parent == tmpl {
		ca.key = key
		if ca.cert, err = x509.ParseCertificate(der); err != nil {
			t.Fatal(err)
		}
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(ca.dir, name+".crt"), filepath.Join(ca.dir, name+".key")
	for path, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: der}, keyFile: {Type: "EC PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certFile, keyFile
}

// TLSConfig returns a config presenting certFile and trusting only the CA, for
// both servers and clients.
func (ca *CA) TLSConfig(t *testing.T, certFile, keyFile string) *tls.Config {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair},
		RootCAs: pool, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert,
	}
}

// Member is a team member as Hive reports it.
type Member struct {
	Kind          string `json:"kind"`
	Principal     string `json:"principal"`
	Username      string `json:"username"`
	CanHoldHandle bool   `json:"can_hold_handle"`
}

// FakeHive serves GET /v1/directory/teams over mTLS like Hive does.
type FakeHive struct {
	URL string

	mu          sync.Mutex
	rev         int
	teams       map[string][]Member
	projects    map[string][]string
	leads       map[string][]string
	raw         string
	full, unmod int
}

// StartFakeHive starts a fake Hive with no teams, accepting only clients
// certified as "combine".
func StartFakeHive(t *testing.T, ca *CA) *FakeHive {
	t.Helper()
	h := &FakeHive{teams: map[string][]Member{}, projects: map[string][]string{}, leads: map[string][]string{}}
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	certFile, keyFile := ca.Issue(t, "hive")
	srv.TLS = ca.TLSConfig(t, certFile, keyFile)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	h.URL = srv.URL
	return h
}

// Set replaces a team; nil members delete it.
func (h *FakeHive) Set(slug string, members []Member) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rev++
	if members == nil {
		delete(h.teams, slug)
		return
	}
	h.teams[slug] = members
}

// SetProjects replaces the IDs of the projects that a team owns.
func (h *FakeHive) SetProjects(slug string, ids ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rev++
	h.projects[slug] = ids
}

// SetLeads replaces the Leads of a project.
func (h *FakeHive) SetLeads(project string, agents ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rev++
	h.leads[project] = agents
}

// Break makes every answer the given body until called with "".
func (h *FakeHive) Break(body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.raw = body
}

// ETag returns the ETag of the current teams.
func (h *FakeHive) ETag() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.etag()
}

func (h *FakeHive) etag() string { return "epoch-" + strconv.Itoa(h.rev) + "-hash" }

// Counts returns how many full and 304 answers were sent.
func (h *FakeHive) Counts() (full, notModified int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.full, h.unmod
}

func (h *FakeHive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/v1/directory/teams" {
		http.NotFound(w, r)
		return
	}
	if r.TLS.PeerCertificates[0].Subject.CommonName != "combine" {
		http.Error(w, `{"title":"Forbidden"}`, http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if h.raw != "" {
		_, _ = io.WriteString(w, h.raw)
		return
	}
	etag := h.etag()
	w.Header().Set("ETag", `"`+etag+`"`)
	if r.Header.Get("If-None-Match") == `"`+etag+`"` {
		h.unmod++
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.full++
	teams := []map[string]any{}
	for slug, members := range h.teams {
		projects := []map[string]any{}
		for _, id := range h.projects[slug] {
			project := map[string]any{"id": id, "name": "project " + id}
			if len(h.leads[id]) > 0 {
				project["lead_agent_ids"] = h.leads[id]
			}
			projects = append(projects, project)
		}
		teams = append(teams, map[string]any{
			"id": "tm_" + slug, "slug": slug, "display_name": slug, "sharkfin_handle": nil, "members": members, "projects": projects,
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"$schema": "x", "etag": etag, "teams": teams})
}
