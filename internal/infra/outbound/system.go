package outbound

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/net/http/httpproxy"

	"github.com/Work-Fort/Combine/internal/domain"
)

// StaleCAFile is when a certificate file that is no longer current can be
// deleted. Git operations that still use it are long finished by then.
const StaleCAFile = 7 * 24 * time.Hour

// System is the domain.NetworkSystem of the machine.
type System struct {
	// CADir is where WriteCAFile keeps its files.
	CADir string
}

var _ domain.NetworkSystem = System{}

// EnvironmentProxies implements domain.NetworkSystem.
func (System) EnvironmentProxies() domain.ProxySettings {
	proxies := domain.ProxySettings(*httpproxy.FromEnvironment())
	// Not a Go convention, but git honors it.
	all := os.Getenv("all_proxy")
	if all == "" {
		all = os.Getenv("ALL_PROXY")
	}
	if proxies.HTTPProxy == "" {
		proxies.HTTPProxy = all
	}
	if proxies.HTTPSProxy == "" {
		proxies.HTTPSProxy = all
	}
	return proxies
}

// ReadCACert implements domain.NetworkSystem.
func (System) ReadCACert(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}

// WriteCAFile implements domain.NetworkSystem.
func (s System) WriteCAFile(extra ...string) (string, error) {
	parts := [][]byte{systemRoots()}
	for _, e := range extra {
		parts = append(parts, []byte(e))
	}
	data := bytes.Join(parts, []byte("\n"))
	dir := s.CADir
	file := filepath.Join(dir, fmt.Sprintf("%x.pem", sha256.Sum256(data)))
	now := time.Now()
	if old, err := os.ReadFile(file); err == nil && bytes.Equal(old, data) {
		return file, os.Chtimes(file, now, now)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, "tmp-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return "", err
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > StaleCAFile {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return file, nil
}

// systemRoots returns the system's certificates in PEM, from where crypto/x509
// looks for them too.
func systemRoots() []byte {
	files := []string{
		"/etc/ssl/certs/ca-certificates.crt",                // Debian, Alpine, Arch
		"/etc/pki/tls/certs/ca-bundle.crt",                  // Fedora
		"/etc/ssl/ca-bundle.pem",                            // openSUSE
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // RHEL
		"/etc/ssl/cert.pem",                                 // Alpine, macOS
	}
	if f := os.Getenv("SSL_CERT_FILE"); f != "" {
		files = []string{f}
	}
	for _, f := range files {
		if data, err := os.ReadFile(f); err == nil {
			return data
		}
	}

	dirs := []string{"/etc/ssl/certs", "/etc/pki/tls/certs"}
	if d := os.Getenv("SSL_CERT_DIR"); d != "" {
		dirs = filepath.SplitList(d)
	}
	var all []byte
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if data, err := os.ReadFile(filepath.Join(d, e.Name())); err == nil {
				all = append(append(all, data...), '\n')
			}
		}
	}
	return all
}
