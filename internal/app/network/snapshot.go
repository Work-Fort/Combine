package network

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// staleCAFile is when a certificate file that is no longer current can be
// deleted. Git operations that still use it are long finished by then.
const staleCAFile = 7 * 24 * time.Hour

var errProxy = errors.New("the configured proxy is not a valid URL")

// Snapshot is the network settings at one moment.
type Snapshot struct {
	// saved means the settings come from the database, not the environment.
	saved    bool
	proxy    func(*url.URL) (*url.URL, error)
	direct   map[string]bool
	secrets  []string
	caFile   string
	caBundle string
	dataDir  string
	key      [sha256.Size]byte
}

// Key is equal for snapshots with the same settings.
func (s *Snapshot) Key() [sha256.Size]byte { return s.key }

// ProxyURL returns the proxy for a request to u, or nil to connect directly.
func (s *Snapshot) ProxyURL(u *url.URL) (*url.URL, error) {
	if s.direct[canonicalHost(u)] {
		return nil, nil
	}
	p, err := s.proxy(u)
	if err != nil {
		return nil, errProxy // the cause holds the URL and so its password
	}
	return p, nil
}

// Proxied reports whether a request to rawURL goes through a proxy.
func (s *Snapshot) Proxied(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	p, err := s.ProxyURL(u)
	return err == nil && p != nil
}

// GitEnv returns env changed so that git reaches the HTTP(S) URL rawURL as the
// settings say. URLs of other schemes leave it as it is.
//
// It decides here whether the proxy applies, rather than passing no_proxy on, so
// that git cannot read the list differently and connect directly to a host that
// was only checked for use through the proxy. Redirects take the same way.
func (s *Snapshot) GitEnv(env []string, rawURL string) ([]string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return env, nil
	}
	if s.saved {
		env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
			name, _, _ := strings.Cut(kv, "=")
			switch strings.ToLower(name) {
			case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
				return true
			}
			return false
		})
		proxy, err := s.ProxyURL(u)
		if err != nil {
			return nil, err
		}
		if proxy != nil {
			if _, ok := proxy.User.Password(); proxy.User != nil && !ok {
				// Without a password git would ask for one.
				p := *proxy
				p.User = url.UserPassword(proxy.User.Username(), "")
				proxy = &p
			}
			env = append(env, "http_proxy="+proxy.String(), "https_proxy="+proxy.String())
		}
	}
	if s.caFile != "" || s.caBundle != "" {
		file, err := s.writeCAFile()
		if err != nil {
			return nil, fmt.Errorf("write upstream certificates: %w", err)
		}
		env = append(env, "GIT_SSL_CAINFO="+file, "GIT_PROXY_SSL_CAINFO="+file)
	}
	return env, nil
}

// writeCAFile returns a file with the system's certificates and the extra ones.
// It is named after its content and never changes, so a running git keeps what
// it started with.
func (s *Snapshot) writeCAFile() (string, error) {
	data := bytes.Join([][]byte{systemRoots(), []byte(s.caFile), []byte(s.caBundle)}, []byte("\n"))
	dir := caDir(s.dataDir)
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
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > staleCAFile {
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

// TLSConfig returns a client configuration that trusts the system's certificates
// and the extra ones.
func (s *Snapshot) TLSConfig() (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.caFile == "" && s.caBundle == "" {
		return cfg, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if s.caFile != "" && !pool.AppendCertsFromPEM([]byte(s.caFile)) {
		return nil, errors.New("the file given by --upstream-ca-cert holds no certificates")
	}
	pool.AppendCertsFromPEM([]byte(s.caBundle))
	cfg.RootCAs = pool
	return cfg, nil
}

// HTTPClient returns a client for requests to any upstream. Call its
// CloseIdleConnections when done.
func (s *Snapshot) HTTPClient() (*http.Client, error) {
	cfg, err := s.TLSConfig()
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	tr.Proxy = func(r *http.Request) (*url.URL, error) { return s.ProxyURL(r.URL) }
	return &http.Client{Transport: tr}, nil
}

var urlUserinfo = regexp.MustCompile(`://[^/\s'"]*@`)

// Redact removes the proxy's credentials from text that git wrote.
func (s *Snapshot) Redact(text string) string {
	if len(s.secrets) == 0 {
		return text
	}
	for _, secret := range s.secrets {
		text = strings.ReplaceAll(text, secret, "[redacted]")
	}
	return urlUserinfo.ReplaceAllString(text, "://")
}

// secretsOf returns each form in which the credentials of proxies could show up,
// longest first. A proxy from the environment may not be a valid URL.
func secretsOf(proxies ...string) []string {
	var out []string
	for _, p := range proxies {
		if _, rest, ok := strings.Cut(p, "://"); ok {
			p = rest
		}
		at := strings.LastIndex(p, "@")
		if at <= 0 {
			continue
		}
		unescape := func(v string) string {
			if d, err := url.PathUnescape(v); err == nil {
				return d
			}
			return v
		}
		userinfo := p[:at]
		rawUser, rawPass, _ := strings.Cut(userinfo, ":")
		user, pass := unescape(rawUser), unescape(rawPass)
		if user == "" && pass == "" {
			continue
		}
		if user != "" {
			out = append(out, user+"@")
		}
		plain := user + ":" + pass
		out = append(out, userinfo+"@", plain, url.UserPassword(user, pass).String(), base64.StdEncoding.EncodeToString([]byte(plain)))
		// Replacing a shorter one everywhere would garble the text, and say
		// more about the password than leaving it.
		for _, v := range []string{rawPass, pass, url.QueryEscape(pass), url.PathEscape(pass)} {
			if len(v) >= 4 {
				out = append(out, v)
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return slices.Compact(out)
}
