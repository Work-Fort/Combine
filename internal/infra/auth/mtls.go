package auth

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/Work-Fort/Combine/internal/infra/certexpiry"
)

// MTLSConfig configures the dedicated agent/service mutual-TLS listener.
type MTLSConfig struct {
	Addr         string
	CertFile     string
	KeyFile      string
	ClientCAFile string
	SANSuffix    string
}

// MTLSReloader serves TLS config for the mTLS listener and dynamically reloads
// the server certificate, key, and multi-root client CA bundle when files change on disk.
type MTLSReloader struct {
	cfg       MTLSConfig
	mu        sync.RWMutex
	cert      *tls.Certificate
	clientCAs *x509.CertPool
	certMTime time.Time
	certSize  int64
	keyMTime  time.Time
	keySize   int64
	caMTime   time.Time
	caSize    int64
}

// NewMTLSReloader loads the server cert/key and client CA pool immediately.
func NewMTLSReloader(cfg MTLSConfig) (*MTLSReloader, error) {
	if cfg.CertFile == "" || cfg.KeyFile == "" || cfg.ClientCAFile == "" {
		return nil, errors.New("mtls requires cert, key, and client CA files")
	}
	r := &MTLSReloader{cfg: cfg}
	if err := r.reloadLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

// Reload forces an immediate reload of the server keypair and client CA bundle.
func (r *MTLSReloader) Reload() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reloadLocked()
}

func (r *MTLSReloader) reloadIfChanged() error {
	cStat, err := os.Stat(r.cfg.CertFile)
	if err != nil {
		return err
	}
	kStat, err := os.Stat(r.cfg.KeyFile)
	if err != nil {
		return err
	}
	caStat, err := os.Stat(r.cfg.ClientCAFile)
	if err != nil {
		return err
	}

	r.mu.RLock()
	unchanged := r.cert != nil &&
		cStat.ModTime().Equal(r.certMTime) && cStat.Size() == r.certSize &&
		kStat.ModTime().Equal(r.keyMTime) && kStat.Size() == r.keySize &&
		caStat.ModTime().Equal(r.caMTime) && caStat.Size() == r.caSize
	r.mu.RUnlock()
	if unchanged {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reloadLocked()
}

func (r *MTLSReloader) reloadLocked() error {
	cStat, err := os.Stat(r.cfg.CertFile)
	if err != nil {
		return fmt.Errorf("stat mtls cert: %w", err)
	}
	kStat, err := os.Stat(r.cfg.KeyFile)
	if err != nil {
		return fmt.Errorf("stat mtls key: %w", err)
	}
	caStat, err := os.Stat(r.cfg.ClientCAFile)
	if err != nil {
		return fmt.Errorf("stat mtls client CA: %w", err)
	}

	cert, err := tls.LoadX509KeyPair(r.cfg.CertFile, r.cfg.KeyFile)
	if err != nil {
		return fmt.Errorf("load mtls server keypair: %w", err)
	}
	caPEM, err := os.ReadFile(r.cfg.ClientCAFile)
	if err != nil {
		return fmt.Errorf("read mtls client CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return fmt.Errorf("no valid CA certs in %s", r.cfg.ClientCAFile)
	}

	r.cert = &cert
	r.clientCAs = pool
	r.certMTime = cStat.ModTime()
	r.certSize = cStat.Size()
	r.keyMTime = kStat.ModTime()
	r.keySize = kStat.Size()
	r.caMTime = caStat.ModTime()
	r.caSize = caStat.Size()
	return nil
}

// TLSConfig returns a TLS 1.3 *tls.Config that enforces verified client
// certificates against ClientCAFile and refreshes materials dynamically.
// It only works on a certexpiry.Listener, so that no connection outlives its certificate.
// CurvePreferences and MaxVersion are left at Go's defaults (preserving X25519MLKEM768).
func (r *MTLSReloader) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			_ = r.reloadIfChanged()
			r.mu.RLock()
			defer r.mu.RUnlock()
			return &tls.Config{
				MinVersion:       tls.VersionTLS13,
				Certificates:     []tls.Certificate{*r.cert},
				ClientCAs:        r.clientCAs,
				ClientAuth:       tls.RequireAndVerifyClientCert,
				VerifyConnection: certexpiry.VerifyConnection(hello.Conn),
			}, nil
		},
	}
}
