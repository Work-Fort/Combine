// Package network manages how Combine reaches upstreams: the proxy and the
// certificates to trust. Connections to other WorkFort services don't use it.
package network

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/log/v2"
	"github.com/google/uuid"
	"golang.org/x/net/http/httpproxy"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Limits on the size of each value, in bytes.
const (
	MaxProxyURL = 2 << 10
	MaxNoProxy  = 16 << 10
	MaxCABundle = 1 << 20
)

// localHosts are never reached through a saved proxy.
var localHosts = []string{"localhost", "127.0.0.1", "::1", "host.docker.internal", "host.containers.internal"}

// Config configures a Service.
type Config struct {
	// Managed allows the settings in the database. Without it only the
	// environment of the process counts.
	Managed bool
	// CACertFile is an optional PEM file to trust, whether or not Managed.
	CACertFile string
	// DataDir is where certificate files for git are kept.
	DataDir string
	// ServiceURLs are Combine's own and those of the services it uses. Their
	// hosts are never reached through a saved proxy.
	ServiceURLs []string
	// HTTP connects to upstreams. If nil, the environment of the process does
	// not count, and Transport fails.
	HTTP domain.UpstreamHTTP
}

// Service reads and changes the network settings.
type Service struct {
	store  domain.Store
	cfg    Config
	direct map[string]bool
	logger *log.Logger
}

// New returns a Service.
func New(store domain.Store, cfg Config, logger *log.Logger) *Service {
	s := &Service{store: store, cfg: cfg, direct: make(map[string]bool), logger: logger}
	for _, h := range localHosts {
		s.direct[h] = true
	}
	for _, raw := range cfg.ServiceURLs {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			s.direct[canonicalHost(u)] = true
		}
	}
	return s
}

// Managed reports whether the settings can be read and changed.
func (s *Service) Managed() bool { return s.cfg.Managed }

// Get returns the saved settings including credentials, or empty ones if none
// were saved.
func (s *Service) Get(ctx context.Context) (domain.NetworkSettings, error) {
	n, err := s.store.GetNetworkSettings(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.NetworkSettings{}, nil
	}
	if err != nil {
		return domain.NetworkSettings{}, err
	}
	return *n, nil
}

// Set validates n and replaces all settings with it. The next operation uses
// them. Errors never repeat a submitted value.
func (s *Service) Set(ctx context.Context, actor domain.SettingActor, n domain.NetworkSettings) error {
	for _, p := range []struct {
		name  string
		value *string
	}{{"http_proxy", &n.HTTPProxy}, {"https_proxy", &n.HTTPSProxy}} {
		*p.value = strings.TrimSpace(*p.value)
		if err := validateProxy(*p.value); err != nil {
			return fmt.Errorf("%w: %s %w", domain.ErrInvalidSetting, p.name, err)
		}
	}
	n.NoProxy = strings.TrimSpace(n.NoProxy)
	if err := validateText(n.NoProxy, MaxNoProxy, ""); err != nil {
		return fmt.Errorf("%w: no_proxy %w", domain.ErrInvalidSetting, err)
	}
	n.CABundle = strings.TrimSpace(n.CABundle)
	if err := validateText(n.CABundle, MaxCABundle, "\r\n\t"); err != nil {
		return fmt.Errorf("%w: ca_bundle %w", domain.ErrInvalidSetting, err)
	}
	if n.CABundle != "" && len(validCerts(n.CABundle)) == 0 {
		return fmt.Errorf("%w: ca_bundle holds no valid PEM certificate", domain.ErrInvalidSetting)
	}

	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	if err := s.store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.SaveNetworkSettings(ctx, &n); err != nil {
			return err
		}
		return tx.CreateNetworkSettingsChange(ctx, &domain.NetworkSettingsChange{ID: id.String(), Actor: actor, CreatedAt: time.Now()})
	}); err != nil {
		return err
	}
	s.logger.Info("network settings changed", "by", actor.Name, "actor_id", actor.ID)
	return nil
}

func validateText(v string, limit int, allowed string) error {
	if len(v) > limit {
		return fmt.Errorf("is longer than %d bytes", limit)
	}
	if strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune(allowed, r) }) {
		return errors.New("contains control characters")
	}
	return nil
}

var proxyHost = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validateProxy(v string) error {
	if v == "" {
		return nil
	}
	if err := validateText(v, MaxProxyURL, ""); err != nil {
		return err
	}
	// The parser's error would repeat the value.
	bad := errors.New("must be an http:// or https:// URL with a host and no path, query or fragment")
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Path != "" || strings.ContainsAny(v, "?#") {
		return bad
	}
	if _, err := netip.ParseAddr(u.Hostname()); err != nil && !proxyHost.MatchString(u.Hostname()) {
		return bad
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return errors.New("has an invalid port")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return errors.New("has an invalid port")
	}
	password, _ := u.User.Password()
	if validateText(u.User.Username()+password, MaxProxyURL, "") != nil {
		return errors.New("contains control characters")
	}
	return nil
}

// Redact returns a proxy URL without its user name and password, and whether it
// had any.
func Redact(proxy string) (string, bool) {
	u, err := url.Parse(proxy)
	if err != nil || u.User == nil {
		return proxy, false
	}
	u.User = nil
	return u.String(), true
}

// Snapshot returns the settings as they are now. An operation takes one when it
// starts and uses it until it ends.
func (s *Service) Snapshot(ctx context.Context) (*Snapshot, error) {
	snap := &Snapshot{dataDir: s.cfg.DataDir}
	var n *domain.NetworkSettings
	if s.cfg.Managed {
		var err error
		if n, err = s.store.GetNetworkSettings(ctx); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
	}
	var proxies httpproxy.Config
	if n != nil {
		snap.saved = true
		snap.caBundle = strings.Join(validCerts(n.CABundle), "")
		proxies = httpproxy.Config{HTTPProxy: n.HTTPProxy, HTTPSProxy: n.HTTPSProxy, NoProxy: strings.Join(strings.Fields(n.NoProxy), ",")}
		snap.direct = s.direct
	} else if s.cfg.HTTP != nil {
		proxies = s.cfg.HTTP.EnvironmentProxies()
	}
	snap.proxy = proxies.ProxyFunc()
	snap.secrets = secretsOf(proxies.HTTPProxy, proxies.HTTPSProxy)

	if s.cfg.CACertFile != "" {
		data, err := os.ReadFile(s.cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read upstream CA cert: %w", err)
		}
		snap.caFile = string(data)
	}
	snap.key = sha256.Sum256(fmt.Appendf(nil, "%t%q%q%q%q%q", snap.saved,
		proxies.HTTPProxy, proxies.HTTPSProxy, proxies.NoProxy, snap.caBundle, snap.caFile))
	return snap, nil
}

// Transport returns a transport for requests to any upstream, as snap says. Call
// done after the last request.
func (s *Service) Transport(snap *Snapshot) (t domain.HTTPTransport, done func(), err error) {
	if s.cfg.HTTP == nil {
		return nil, nil, errors.New("connections to upstreams over HTTP are not set up")
	}
	return s.cfg.HTTP.Transport(snap)
}

// validCerts returns the certificates in data, each in PEM. Anything else is
// dropped, since one bad block would make git reject the whole file.
func validCerts(data string) []string {
	var out []string
	for rest := []byte(data); ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			return out
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err == nil {
			out = append(out, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})))
		}
	}
}

func canonicalHost(u *url.URL) string {
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// caDir is where WriteCAFile keeps its files.
func caDir(dataDir string) string { return filepath.Join(dataDir, "upstream-ca") }
