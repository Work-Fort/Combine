// Package certexpiry ends connections and refuses requests once the client
// certificate they came with has expired.
package certexpiry

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

// expiryRecheck bounds how long a connection relies on a single timer, so that a
// clock that is set forward, or a suspended machine, can't keep it open for long.
const expiryRecheck = 30 * time.Second

var errClientCertExpired = errors.New("the client certificate has expired")

func certExpired(leaf *x509.Certificate) bool { return !time.Now().Before(leaf.NotAfter) }

// Listener returns ln for a server that uses VerifyConnection. Each
// connection ends when the client certificate that opened it does, with every
// request and stream on it.
func Listener(ln net.Listener) net.Listener { return expiringListener{ln} }

type expiringListener struct{ net.Listener }

func (l expiringListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &expiringConn{Conn: c}, nil
}

// expiringConn is a connection that closes itself at a set time.
type expiringConn struct {
	net.Conn
	mu     sync.Mutex
	timer  *time.Timer
	closed bool
}

// closeWhenExpired closes the connection once leaf is no longer valid.
func (c *expiringConn) closeWhenExpired(leaf *x509.Certificate) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	// Round strips the monotonic clock: only the wall clock says what is valid.
	left := leaf.NotAfter.Sub(time.Now().Round(0))
	c.timer = time.AfterFunc(min(max(left, 0), expiryRecheck), func() {
		if certExpired(leaf) {
			c.Close() //nolint:errcheck,gosec // it is gone either way
			return
		}
		c.closeWhenExpired(leaf)
	})
}

func (c *expiringConn) Close() error {
	c.mu.Lock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	return c.Conn.Close()
}

// VerifyConnection returns a tls.Config.VerifyConnection for conn. Unlike
// VerifyPeerCertificate it also runs for resumed sessions.
func VerifyConnection(conn net.Conn) func(tls.ConnectionState) error {
	return func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("client certificate required")
		}
		leaf := state.PeerCertificates[0]
		if certExpired(leaf) {
			return errClientCertExpired
		}
		c, ok := conn.(*expiringConn)
		if !ok {
			return errors.New("the listener can't end connections when their certificate expires")
		}
		c.closeWhenExpired(leaf)
		return nil
	}
}

// Refuse refuses requests whose client certificate has expired since
// the connection was opened, and closes the connection.
func Refuse(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 && certExpired(r.TLS.PeerCertificates[0]) {
			w.Header().Set("Connection", "close")
			http.Error(w, errClientCertExpired.Error(), http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
