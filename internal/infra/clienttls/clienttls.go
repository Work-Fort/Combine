// Package clienttls makes TLS configurations and HTTP clients for calls to other
// servers, with CA bundles and client certificates from files.
package clienttls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

// LoadCertPool returns a copy of the system cert pool (or an empty pool if
// unavailable) with PEM certificates from caCertPath appended when non-empty.
func LoadCertPool(caCertPath string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caCertPath == "" {
		return pool, nil
	}
	pemBytes, err := os.ReadFile(caCertPath)
	if err != nil {
		return nil, fmt.Errorf("read CA bundle %s: %w", caCertPath, err)
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("no valid PEM certificates found in %s", caCertPath)
	}
	return pool, nil
}

type certPoolReloader struct {
	path    string
	mu      sync.RWMutex
	pool    *x509.CertPool
	modTime time.Time
	size    int64
}

func newCertPoolReloader(caCertPath string) (*certPoolReloader, error) {
	r := &certPoolReloader{path: caCertPath}
	if err := r.reloadLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *certPoolReloader) get() (*x509.CertPool, error) {
	st, err := os.Stat(r.path)
	if err != nil {
		r.mu.RLock()
		pool := r.pool
		r.mu.RUnlock()
		if pool != nil {
			return pool, nil
		}
		return nil, err
	}

	r.mu.RLock()
	unchanged := r.pool != nil && st.ModTime().Equal(r.modTime) && st.Size() == r.size
	pool := r.pool
	r.mu.RUnlock()
	if unchanged {
		return pool, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reloadLocked(); err != nil {
		if r.pool != nil {
			return r.pool, nil
		}
		return nil, err
	}
	return r.pool, nil
}

func (r *certPoolReloader) reloadLocked() error {
	st, err := os.Stat(r.path)
	if err != nil {
		return fmt.Errorf("stat CA bundle %s: %w", r.path, err)
	}
	pool, err := LoadCertPool(r.path)
	if err != nil {
		return err
	}
	r.pool = pool
	r.modTime = st.ModTime()
	r.size = st.Size()
	return nil
}

// NewHTTPClient returns an *http.Client trusting the system cert pool plus
// caCertPath (if non-empty). When caCertPath is set, the CA bundle is
// dynamically reloaded on disk changes so multi-root rotations work without restarts.
func NewHTTPClient(caCertPath string, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if caCertPath == "" {
		return &http.Client{Timeout: timeout}, nil
	}
	reloader, err := newCertPoolReloader(caCertPath)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		pool, err := reloader.get()
		if err != nil {
			return nil, err
		}
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		dialer := &net.Dialer{Timeout: timeout}
		rawConn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		tlsConn := tls.Client(rawConn, &tls.Config{
			RootCAs:    pool,
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, err
		}
		return tlsConn, nil
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}, nil
}

// ClientTLSConfig builds a TLS 1.3 client configuration presenting certFile/keyFile
// and verifying the server against caCertFile (if non-empty).
func ClientTLSConfig(certFile, keyFile, caCertFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" {
		return nil, errors.New("client cert and key are required")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load client keypair: %w", err)
	}
	pool, err := LoadCertPool(caCertFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
	}, nil
}

// NewMTLSHTTPClient constructs an *http.Client configured with ClientTLSConfig.
func NewMTLSHTTPClient(certFile, keyFile, caCertFile string, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tlsCfg, err := ClientTLSConfig(certFile, keyFile, caCertFile)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}, nil
}
