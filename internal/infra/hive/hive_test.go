package hive

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/log/v2"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/health"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// selfSigned writes a certificate that serves as its own CA.
func selfSigned(t *testing.T, dir, name string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		IsCA:        true, BasicConstraintsValid: true,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	for path, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: der}, keyFile: {Type: "EC PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certFile, keyFile
}

// newHive starts a fake Hive that requires a client certificate.
func newHive(t *testing.T, h http.HandlerFunc) (*Syncer, domain.Store, Config) {
	t.Helper()
	dir := t.TempDir()
	srvCert, srvKey := selfSigned(t, dir, "hive")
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
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = log.New(io.Discard).StandardLog()
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := Config{URL: srv.URL + "/", CertFile: cliCert, KeyFile: cliKey, CACertFile: srvCert}
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return NewSyncer(client, st, log.New(io.Discard)), st, cfg
}

func doc(etag, member string) string {
	return `{"etag":"` + etag + `","teams":[{"id":"t1","slug":"eng","display_name":"Eng","sharkfin_handle":null,"members":[` +
		`{"kind":"agent","principal":"` + member + `","username":"` + member + `","can_hold_handle":false}]}]}`
}

func TestSync(t *testing.T) {
	var (
		body, gotPath, gotMatch string
		respond                 http.HandlerFunc
	)
	s, st, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMatch = r.URL.Path, r.Header.Get("If-None-Match")
		if respond != nil {
			respond(w, r)
			return
		}
		_, _ = io.WriteString(w, body)
	})
	ctx := context.Background()
	clock := time.Unix(1700000000, 0).UTC()
	s.now = func() time.Time { return clock }
	get := func() domain.TeamDirectory {
		t.Helper()
		d, err := st.GetTeamDirectory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return *d
	}

	// A failure before the first success leaves "never synced".
	respond = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) }
	if err := s.Sync(ctx); err == nil || !get().CheckedAt.IsZero() {
		t.Fatalf("unrequested 304 accepted: %v", err)
	}
	respond, body = nil, doc("e-9", "bot")
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/directory/teams" || gotMatch != "" {
		t.Errorf("first request: path %q, If-None-Match %q", gotPath, gotMatch)
	}
	good := get()
	if good.ETag != "e-9" || good.Teams[0].Members[0].ID != "bot" || !good.CheckedAt.Equal(clock) || good.LastError != "" {
		t.Fatalf("directory = %+v", good)
	}

	// Every bad answer keeps the copy and its age.
	valid := doc("e-10", "other")
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code); _, _ = io.WriteString(w, valid) }
	}
	text := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }
	}
	for name, h := range map[string]http.HandlerFunc{
		"server error": status(500),
		"forbidden":    status(403),
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		},
		"no content": status(204),
		"cut short with a length": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100000")
			_, _ = io.WriteString(w, valid)
		},
		"cut short JSON":    text(valid[:len(valid)-5]),
		"empty":             text(""),
		"not JSON":          text("<html>"),
		"trailing data":     text(valid + valid),
		"null":              text("null"),
		"empty object":      text("{}"),
		"no teams":          text(`{"etag":"e-10"}`),
		"null teams":        text(`{"etag":"e-10","teams":null}`),
		"count, no teams":   text(`{"etag":"e-10","team_count":1}`),
		"count too low":     text(strings.Replace(valid, `"teams"`, `"team_count":0,"teams"`, 1)),
		"count too high":    text(strings.Replace(valid, `"teams"`, `"team_count":2,"teams"`, 1)),
		"negative count":    text(`{"etag":"e-10","team_count":-1,"teams":[]}`),
		"null count":        text(`{"etag":"e-10","team_count":null}`),
		"count wrong type":  text(`{"etag":"e-10","team_count":"none","teams":[]}`),
		"no etag":           text(`{"teams":[]}`),
		"etag with a quote": text(`{"etag":"a\"b","teams":[]}`),
		"members no list":   text(`{"etag":"e","teams":[{"id":"t1","slug":"eng","members":{}}]}`),
		"null member":       text(`{"etag":"e","teams":[{"id":"t1","slug":"eng","members":[null]}]}`),
		"no id":             text(`{"etag":"e","teams":[{"slug":"eng","members":[]}]}`),
		"bad slug":          text(`{"etag":"e","teams":[{"id":"t1","slug":"Eng ","members":[]}]}`),
		"duplicate slug":    text(`{"etag":"e","teams":[{"id":"t1","slug":"eng","members":[]},{"id":"t2","slug":"eng","members":[]}]}`),
		"duplicate id":      text(`{"etag":"e","teams":[{"id":"t1","slug":"eng","members":[]},{"id":"t1","slug":"ops","members":[]}]}`),
		"unknown kind":      text(strings.Replace(valid, `"agent"`, `"robot"`, 1)),
		"no principal":      text(strings.Replace(valid, `"principal":"other"`, `"principal":""`, 1)),
		"wrong type":        text(strings.Replace(valid, `"principal":"other"`, `"principal":7`, 1)),
	} {
		respond, clock = h, clock.Add(time.Second)
		err := s.Sync(ctx)
		got := get()
		if err == nil || got.ETag != good.ETag || !reflect.DeepEqual(got.Teams, good.Teams) || !got.CheckedAt.Equal(good.CheckedAt) {
			t.Errorf("%s: err %v, directory %+v", name, err, got)
		}
		if got.LastError == "" || !got.LastAttemptAt.Equal(clock) {
			t.Errorf("%s: failure not recorded: %+v", name, got)
		}
	}

	// A 304 counts as a successful check.
	clock = clock.Add(time.Minute)
	respond = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != `"e-9"` {
			t.Errorf("If-None-Match = %q", r.Header.Get("If-None-Match"))
		}
		w.WriteHeader(http.StatusNotModified)
	}
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got := get(); !got.CheckedAt.Equal(clock) || got.LastError != "" || !reflect.DeepEqual(got.Teams, good.Teams) {
		t.Errorf("after 304: %+v", got)
	}

	// An ETag that looks older (a restored Hive) is still a change.
	respond, body = nil, doc("e-2", "restored")
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.ETag != "e-2" || got.Teams[0].Members[0].ID != "restored" {
		t.Errorf("older-looking ETag ignored: %+v", got)
	}
	body = `{"etag":"e-3","teams":[]}`
	if err := s.Sync(ctx); err != nil || len(get().Teams) != 0 {
		t.Errorf("empty directory: %v, %+v", err, get())
	}
}

// A shorter interval applies to the current wait, not after it.
func TestWakeAppliesInterval(t *testing.T) {
	s, st, _ := newHive(t, func(http.ResponseWriter, *http.Request) {})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := st.SetSetting(ctx, domain.SettingHiveSyncInterval, "15m"); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool)
	last := time.Now().Add(-time.Minute)
	go func() { done <- s.wait(ctx, last) }()
	s.Wake()
	select {
	case <-done:
		t.Fatal("waking alone ended the wait")
	case <-time.After(50 * time.Millisecond):
	}
	if err := st.SetSetting(ctx, domain.SettingHiveSyncInterval, "5s"); err != nil {
		t.Fatal(err)
	}
	s.Wake()
	if !<-done {
		t.Error("the new interval was not applied")
	}
}

func TestSyncWithoutUsableCertificate(t *testing.T) {
	s, st, cfg := newHive(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, doc("e", "bot")) })
	ctx := context.Background()
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// Certificates are re-read, so a swapped one takes effect without a restart.
	other, otherKey := selfSigned(t, t.TempDir(), "stranger")
	for from, to := range map[string]string{other: cfg.CertFile, otherKey: cfg.KeyFile} {
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sync(ctx); err == nil {
		t.Error("synced with an untrusted client certificate")
	}
	if err := os.Remove(cfg.CertFile); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(ctx); err == nil {
		t.Error("synced without a client certificate")
	}
	if d, err := st.GetTeamDirectory(ctx); err != nil || len(d.Teams) != 1 || strings.Contains(d.LastError, "https://") {
		t.Errorf("directory = %+v, %v", d, err)
	}
}

// testdata/directory.json was captured from Hive's own REST handler. The other
// samples are what Hive sends once it uses the Proto type, which leaves out the
// empty team's members.
func TestParseDirectorySamples(t *testing.T) {
	captured, err := os.ReadFile("testdata/directory.json")
	if err != nil {
		t.Fatal(err)
	}
	const etag = "05d78b00149f1c8fd466d535d55beb50-6-5b6d74f7373b7d1d"
	msg := &hivev1.TeamDirectory{Etag: etag, Teams: []*hivev1.DirectoryTeam{
		{Id: "tm_4afa36a4cc47c09e", Slug: "empty-team", DisplayName: "Empty Team"},
		{Id: "tm_349d36979dffad9e", Slug: "team-a", DisplayName: "team-a", Members: []*hivev1.DirectoryTeamMember{
			{Kind: "agent", Principal: "agent-alpha", Username: "agent-alpha"},
			{Kind: "agent", Principal: "agent-infra", Username: "agent-infra"},
			{Kind: "user", Principal: "sub-alice", Username: "alice", CanHoldHandle: true},
		}},
	}}
	withoutCount := marshal(t, msg)
	msg.TeamCount = proto.Int32(2)
	withCount := marshal(t, msg)
	if strings.Count(withCount, `"members"`) != 1 || !strings.Contains(withCount, `"team_count":2`) || strings.Contains(withoutCount, "team_count") {
		t.Fatalf("unexpected samples: %s, %s", withCount, withoutCount)
	}

	member := func(kind, id, username string) domain.TeamMember {
		return domain.TeamMember{Principal: domain.Principal{Kind: kind, ID: id}, Username: username}
	}
	want := &directory{etag: etag, teams: []domain.Team{
		{ID: "tm_4afa36a4cc47c09e", Slug: "empty-team", DisplayName: "Empty Team", Members: []domain.TeamMember{}, Projects: []domain.TeamProject{}},
		{ID: "tm_349d36979dffad9e", Slug: "team-a", DisplayName: "team-a", Members: []domain.TeamMember{
			member("agent", "agent-alpha", "agent-alpha"), member("agent", "agent-infra", "agent-infra"), member("user", "sub-alice", "alice"),
		}, Projects: []domain.TeamProject{}},
	}}
	for name, body := range map[string]string{"captured": string(captured), "proto": withCount, "proto without count": withoutCount} {
		if got, err := parseDirectory([]byte(body)); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func marshal(t *testing.T, m proto.Message) string {
	t.Helper()
	b, err := wire.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// With a count of 0, the teams list may be left out.
func TestParseEmptyDirectory(t *testing.T) {
	sample := marshal(t, &hivev1.TeamDirectory{Etag: "e", TeamCount: proto.Int32(0)})
	if strings.Contains(sample, `"teams"`) {
		t.Fatalf("sample has a teams list: %s", sample)
	}
	for _, body := range []string{sample, `{"etag":"e","team_count":0,"teams":[]}`, `{"etag":"e","teams":[]}`} {
		if d, err := parseDirectory([]byte(body)); err != nil || d.etag != "e" || len(d.teams) != 0 {
			t.Errorf("%s: %+v, %v", body, d, err)
		}
	}
}

// An empty team may come with an empty, a null or no members list. It must not
// fail the sync, and it replaces the members the team had before.
func TestSyncEmptyTeam(t *testing.T) {
	data, err := os.ReadFile("testdata/directory.json")
	if err != nil {
		t.Fatal(err)
	}
	const empty = `,"members":[]`
	if strings.Count(string(data), empty) != 1 {
		t.Fatal("testdata/directory.json needs exactly one empty team")
	}
	for name, members := range map[string]string{"empty": empty, "null": `,"members":null`, "missing": ""} {
		t.Run(name, func(t *testing.T) {
			body := `{"etag":"e-1","teams":[{"id":"tm_4afa36a4cc47c09e","slug":"empty-team","members":[` +
				`{"kind":"agent","principal":"bot","username":"bot"}]}]}`
			s, st, _ := newHive(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) })
			ctx := context.Background()
			if err := s.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if d, err := st.GetTeamDirectory(ctx); err != nil || len(d.Teams) != 1 || len(d.Teams[0].Members) != 1 {
				t.Fatalf("before: %+v, %v", d, err)
			}
			body = strings.Replace(string(data), empty, members, 1)
			if err := s.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			d, err := st.GetTeamDirectory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Teams) != 2 || d.Teams[0].Slug != "empty-team" || len(d.Teams[0].Members) != 0 || len(d.Teams[1].Members) != 3 {
				t.Errorf("after: %+v", d)
			}
		})
	}
}

func TestNewClientValidation(t *testing.T) {
	for _, u := range []string{"", "http://hive.example", "hive.example", "https://", "https://u:p@hive.example", "https://hive.example?x=1"} {
		if _, err := NewClient(Config{URL: u, CertFile: "c", KeyFile: "k"}); err == nil {
			t.Errorf("accepted URL %q", u)
		}
	}
	if _, err := NewClient(Config{URL: "https://hive.example"}); err == nil {
		t.Error("accepted a missing client certificate")
	}
}

func TestHealthCheck(t *testing.T) {
	fail := true
	s, st, cfg := newHive(t, func(w http.ResponseWriter, _ *http.Request) {
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, doc("e-1", "bot"))
	})
	ctx := context.Background()
	start := time.Now()
	clock := start
	s.now = func() time.Time { return clock }
	if err := st.SetSetting(ctx, domain.SettingHiveSyncInterval, "2m"); err != nil {
		t.Fatal(err)
	}

	if r := s.HealthCheck(ctx); r.Severity != health.SeverityOK {
		t.Errorf("at start = %+v, want ok", r)
	}
	// Fails for 5 × 2m: degraded, without Hive's address in the message.
	clock = start.Add(10 * time.Minute)
	s.report(ctx, s.Sync(ctx))
	r := s.HealthCheck(ctx)
	if r.Severity != health.SeverityWarning || !strings.Contains(r.Message, "the last sync failed") {
		t.Errorf("after failures = %+v, want warning", r)
	}
	if host := strings.TrimSuffix(strings.TrimPrefix(cfg.URL, "https://"), "/"); strings.Contains(r.Message, host) {
		t.Errorf("message names Hive: %q", r.Message)
	}

	fail = false
	s.report(ctx, s.Sync(ctx))
	if r := s.HealthCheck(ctx); r.Severity != health.SeverityOK {
		t.Errorf("after recovery = %+v, want ok", r)
	}
	if got := testutil.ToFloat64(lastSuccessGauge); got != float64(clock.Unix()) {
		t.Errorf("last success gauge = %v, want %v", got, clock.Unix())
	}
	// The floor is 5m even with a short interval.
	if err := st.SetSetting(ctx, domain.SettingHiveSyncInterval, "5s"); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(4 * time.Minute)
	if r := s.HealthCheck(ctx); r.Severity != health.SeverityOK {
		t.Errorf("4m after success at 5s interval = %+v, want ok", r)
	}
}

// Callers that miss something at the same time share a request that starts after
// they asked, and a failure is not shared.
func TestRefresh(t *testing.T) {
	var requests atomic.Int32
	release := make(chan struct{})
	s, st, _ := newHive(t, func(w http.ResponseWriter, _ *http.Request) {
		n := requests.Add(1)
		if n == 1 {
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, doc(fmt.Sprintf("e%d", n), fmt.Sprintf("agent-%d", n)))
	})
	first := make(chan error, 1)
	go func() { first <- s.Sync(t.Context()) }()
	for requests.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	const callers = 5
	done := make(chan error, callers)
	for range callers {
		go func() { done <- s.Refresh(t.Context()) }()
	}
	time.Sleep(50 * time.Millisecond) // until they wait
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	for range callers {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if n := requests.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
	dir, err := st.GetTeamDirectory(t.Context())
	if err != nil || dir.ETag != "e2" {
		t.Errorf("directory = %+v, %v", dir, err)
	}
	if err := s.Refresh(t.Context()); err != nil || requests.Load() != 3 {
		t.Errorf("a later refresh: %v, %d requests", err, requests.Load())
	}
}
