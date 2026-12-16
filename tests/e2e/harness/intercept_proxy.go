package harness

import (
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Site is a server on the far side of an InterceptProxy.
type Site struct {
	// CA signs the certificate that the client sees.
	CA      *CA
	Handler http.Handler
}

// InterceptProxy is an HTTP proxy that requires a password and terminates TLS,
// as company proxies do. Its sites, by host name, can only be reached through it.
type InterceptProxy struct {
	Addr string

	mu   sync.Mutex
	hits map[string]int
}

// Hits returns how many connections were made to host.
func (p *InterceptProxy) Hits(host string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits[host]
}

// connListener hands one connection to an http.Server.
type connListener struct {
	conns chan net.Conn
	addr  net.Addr
}

func (l *connListener) Accept() (net.Conn, error) {
	if c, ok := <-l.conns; ok {
		return c, nil
	}
	return nil, net.ErrClosed
}
func (l *connListener) Close() error   { return nil }
func (l *connListener) Addr() net.Addr { return l.addr }

// StartInterceptProxy starts a proxy for sites.
func StartInterceptProxy(t *testing.T, user, password string, sites map[string]Site) *InterceptProxy {
	t.Helper()
	p := &InterceptProxy{hits: make(map[string]int)}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))

	listeners := make(map[string]*connListener)
	for host, site := range sites {
		l := &connListener{conns: make(chan net.Conn), addr: &net.TCPAddr{}}
		srv := &http.Server{Handler: site.Handler, ReadHeaderTimeout: 10 * time.Second}
		pair, err := tls.LoadX509KeyPair(site.CA.IssueServer(t, host))
		if err != nil {
			t.Fatal(err)
		}
		cfg := &tls.Config{Certificates: []tls.Certificate{pair}}
		go srv.Serve(tls.NewListener(l, cfg)) //nolint:errcheck
		t.Cleanup(func() {
			close(l.conns)
			_ = srv.Close()
		})
		listeners[host] = l
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != want {
			w.Header().Set("Proxy-Authenticate", `Basic realm="company"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		host, port, err := net.SplitHostPort(r.Host)
		l := listeners[host]
		if err != nil || r.Method != http.MethodConnect || l == nil || port != "443" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		p.mu.Lock()
		p.hits[host]++
		p.mu.Unlock()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			_ = conn.Close()
			return
		}
		l.conns <- conn
	}))
	// Registered last, so it runs before the listeners close.
	t.Cleanup(srv.Close)
	p.Addr = srv.Listener.Addr().String()
	return p
}
