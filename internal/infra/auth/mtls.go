package auth

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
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
// It only works on an ExpiringListener, so that no connection outlives its certificate.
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
				VerifyConnection: endWithCertificate(hello.Conn),
			}, nil
		},
	}
}

// ExtractMTLSIdentity extracts an Identity from a verified TLS peer
// certificate. When sanSuffix is non-empty, it finds a DNS SAN matching
// <single-label><normalized-suffix>. Otherwise it falls back to Subject.CN.
func ExtractMTLSIdentity(state *tls.ConnectionState, sanSuffix string) (domain.Caller, error) {
	if state == nil || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return domain.Caller{}, errors.New("client certificate required")
	}
	leaf := state.VerifiedChains[0][0]

	var name string
	if sanSuffix != "" {
		suffix := "." + strings.TrimPrefix(sanSuffix, ".")
		for _, dns := range leaf.DNSNames {
			if strings.HasSuffix(dns, suffix) {
				label := strings.TrimSuffix(dns, suffix)
				if label != "" && !strings.Contains(label, ".") {
					name = label
					break
				}
			}
		}
		if name == "" {
			return domain.Caller{}, fmt.Errorf("client certificate missing DNS SAN with suffix %q", suffix)
		}
	} else {
		name = strings.TrimSpace(leaf.Subject.CommonName)
		if name == "" {
			return domain.Caller{}, errors.New("client certificate missing subject common name")
		}
	}

	return domain.Caller{
		Subject:    name,
		Username:   name,
		Name:       name,
		AuthMethod: "mtls",
		Type:       domain.IdentityTypeAgent,
		Principal:  domain.Principal{Kind: domain.PrincipalAgent, ID: name},
		NameTrust:  domain.NameVouched,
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
