package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// parseInternalURLs splits comma-separated entries and validates them. Errors
// give the position of a bad entry, not its text, which may hold a password.
func parseInternalURLs(raw []string) ([]string, error) {
	var out []string
	for _, entry := range raw {
		for _, s := range strings.Split(entry, ",") {
			if s = strings.TrimSpace(s); s == "" {
				continue
			}
			n := len(out) + 1
			u, err := url.Parse(s)
			switch {
			case err != nil:
				return nil, fmt.Errorf("entry %d is not a valid URL", n)
			case u.Scheme != "http" && u.Scheme != "https":
				return nil, fmt.Errorf("entry %d must start with http:// or https://", n)
			case u.Hostname() == "":
				return nil, fmt.Errorf("entry %d has no host", n)
			case u.User != nil || strings.ContainsAny(s, "?#"):
				return nil, fmt.Errorf("entry %d must not have user info, a query or a fragment", n)
			}
			out = append(out, strings.TrimRight(u.String(), "/"))
		}
	}
	return out, nil
}

// parseMTLSPublicURL validates the optional base URL of the mTLS listener like
// an internal URL.
func parseMTLSPublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.Contains(raw, ",") {
		return "", errors.New("must be a single URL")
	}
	urls, err := parseInternalURLs([]string{raw})
	if err != nil {
		return "", errors.New(strings.TrimPrefix(err.Error(), "entry 1 "))
	}
	return urls[0], nil
}

// LinkBaseURL returns the base URL for links in the response to a request with
// this Host header. Requests on the mTLS listener get the mTLS public URL when
// one is set. Otherwise the first internal URL with the address of host wins,
// then the public URL. fallback reports an mTLS request that got the public
// URL, which mTLS clients usually cannot use.
func (c *Config) LinkBaseURL(host string, viaMTLS bool) (base string, fallback bool) {
	if viaMTLS && c.MTLS.PublicURL != "" {
		return c.MTLS.PublicURL, false
	}
	base, internal := c.HTTP.internalURL(host)
	if internal {
		return base, false
	}
	return base, viaMTLS
}

// BaseURL returns the base URL for links in the response to a request with this
// Host header: the first internal URL with that address, or else the public URL.
// The header only selects a configured URL and never becomes part of a link.
func (c HTTPConfig) BaseURL(host string) string {
	base, _ := c.internalURL(host)
	return base
}

// internalURL returns the first internal URL with the address of host, or else
// the public URL, and whether it is an internal one.
func (c HTTPConfig) internalURL(host string) (string, bool) {
	for _, internal := range c.InternalURLs {
		u, err := url.Parse(internal)
		if err == nil && address(u.Scheme, u.Host) == address(u.Scheme, host) {
			return internal, true
		}
	}
	return c.PublicURL, false
}

// address normalizes a host with an optional port for comparison.
func address(scheme, host string) string {
	u := url.URL{Host: host}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return strings.ToLower(u.Hostname()) + " " + port
}
