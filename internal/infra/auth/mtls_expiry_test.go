package auth

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// shortLived returns a client certificate that ends at notAfter.
func (ca *testCA) shortLived(t *testing.T, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "agent-1"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// countingCache tells when a session can be resumed.
type countingCache struct {
	tls.ClientSessionCache
	puts chan struct{}
}

func (c countingCache) Put(key string, s *tls.ClientSessionState) {
	c.ClientSessionCache.Put(key, s)
	if s != nil {
		select {
		case c.puts <- struct{}{}:
		default:
		}
	}
}

// An idle connection, a running stream and a resumed session all end with the
// certificate, and it opens no new connection.
func TestConnectionsEndWithTheirCertificate(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t, "ca")
	certFile, keyFile := ca.issueLeaf(t, dir, "server", "server", nil, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, ca.pemCert, 0o600); err != nil {
		t.Fatal(err)
	}
	reloader, err := NewMTLSReloader(MTLSConfig{CertFile: certFile, KeyFile: keyFile, ClientCAFile: caFile})
	if err != nil {
		t.Fatal(err)
	}
	streamEnded := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" {
			_, _ = io.WriteString(w, "ok")
			return
		}
		_, _ = io.WriteString(w, "first\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		streamEnded <- struct{}{}
	}))
	srv.TLS = reloader.TLSConfig()
	srv.Listener = ExpiringListener(srv.Listener)
	srv.StartTLS()
	defer srv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	config := func(cert tls.Certificate) (*tls.Config, chan struct{}) {
		puts := make(chan struct{}, 1)
		return &tls.Config{
			MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: []tls.Certificate{cert},
			ClientSessionCache: countingCache{tls.NewLRUClientSessionCache(4), puts},
		}, puts
	}
	dial := func(cfg *tls.Config, path string) (*tls.Conn, *bufio.Reader) {
		t.Helper()
		nc, err := (&tls.Dialer{Config: cfg}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c := nc.(*tls.Conn)
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := io.WriteString(c, "GET "+path+" HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(c)
		if status, err := r.ReadString('\n'); err != nil || status != "HTTP/1.1 200 OK\r\n" {
			t.Fatalf("GET %s = %q, %v", path, status, err)
		}
		return c, r
	}

	// Certificates count in whole seconds.
	notAfter := time.Now().Add(3 * time.Second).Truncate(time.Second)
	short, puts := config(ca.shortLived(t, notAfter))
	long, _ := config(ca.shortLived(t, notAfter.Add(time.Hour)))
	_, idle := dial(short, "/")
	<-puts
	resumed, resumedReader := dial(short, "/")
	if !resumed.ConnectionState().DidResume {
		t.Error("the second connection didn't resume the session, so it tests nothing")
	}
	_, stream := dial(short, "/stream")
	longConn, longReader := dial(long, "/")

	for name, r := range map[string]*bufio.Reader{"idle": idle, "resumed": resumedReader, "stream": stream} {
		_, err := io.Copy(io.Discard, r)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatalf("%s: still open", name)
		}
		if now := time.Now(); now.Before(notAfter) || now.After(notAfter.Add(5*time.Second)) {
			t.Errorf("%s: ended %s after the certificate", name, now.Sub(notAfter))
		}
	}
	select {
	case <-streamEnded:
	case <-time.After(5 * time.Second):
		t.Error("the handler of the stream still runs")
	}

	// TLS 1.3 clients see the refusal at the first read.
	if c, err := (&tls.Dialer{Config: short}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String()); err == nil {
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Error("the expired certificate opened a connection")
		}
		_ = c.Close()
	}
	// Others go on.
	if _, err := io.WriteString(longConn, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Error(err)
	}
	if _, err := longReader.ReadString('\n'); err != nil {
		t.Errorf("a connection with a valid certificate: %v", err)
	}
}

func TestExpiredCertIsNeverAccepted(t *testing.T) {
	expired := &x509.Certificate{NotAfter: time.Now().Add(-time.Second)}
	valid := &x509.Certificate{NotAfter: time.Now().Add(time.Hour)}
	client, server := net.Pipe()
	defer client.Close()
	conn := &expiringConn{Conn: server}
	defer conn.Close()
	state := func(c *x509.Certificate) tls.ConnectionState {
		return tls.ConnectionState{PeerCertificates: []*x509.Certificate{c}}
	}
	if err := endWithCertificate(conn)(state(expired)); !errors.Is(err, errClientCertExpired) {
		t.Errorf("handshake with an expired certificate: %v", err)
	}
	if err := endWithCertificate(conn)(state(valid)); err != nil {
		t.Errorf("handshake: %v", err)
	}
	if err := endWithCertificate(server)(state(valid)); err == nil {
		t.Error("accepted a connection that can't be ended")
	}

	h := RefuseExpiredCert(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for cert, want := range map[*x509.Certificate]int{expired: 401, valid: 200} {
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
		s := state(cert)
		r.TLS = &s
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || (w.Header().Get("Connection") == "close") != (want == 401) {
			t.Errorf("request = %d %v, want %d", w.Code, w.Header(), want)
		}
	}
}
