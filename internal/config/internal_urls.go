package config

import (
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

// BaseURL returns the base URL for links in the response to a request with this
// Host header: the first internal URL with that address, or else the public URL.
// The header only selects a configured URL and never becomes part of a link.
func (c HTTPConfig) BaseURL(host string) string {
	for _, internal := range c.InternalURLs {
		u, err := url.Parse(internal)
		if err == nil && address(u.Scheme, u.Host) == address(u.Scheme, host) {
			return internal
		}
	}
	return c.PublicURL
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
