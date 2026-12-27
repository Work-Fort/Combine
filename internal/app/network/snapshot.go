package network

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

var errProxy = errors.New("the configured proxy is not a valid URL")

// Snapshot is the network settings at one moment, a domain.UpstreamNetwork.
type Snapshot struct {
	// saved means the settings come from the database, not the environment.
	saved    bool
	proxy    func(*url.URL) (*url.URL, error)
	direct   map[string]bool
	secrets  []string
	caFile   string
	caBundle string
	system   domain.NetworkSystem
	key      [sha256.Size]byte
}

var _ domain.UpstreamNetwork = (*Snapshot)(nil)

// Key is equal for snapshots with the same settings.
func (s *Snapshot) Key() [sha256.Size]byte { return s.key }

// ExtraCAs implements domain.UpstreamNetwork.
func (s *Snapshot) ExtraCAs() (file, settings string) { return s.caFile, s.caBundle }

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
		file, err := s.system.WriteCAFile(s.caFile, s.caBundle)
		if err != nil {
			return nil, fmt.Errorf("write upstream certificates: %w", err)
		}
		env = append(env, "GIT_SSL_CAINFO="+file, "GIT_PROXY_SSL_CAINFO="+file)
	}
	return env, nil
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
