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
// this Host header. See domain.HTTPSettings.
func (c *Config) LinkBaseURL(host string, viaMTLS bool) (base string, fallback bool) {
	return c.Server().HTTP.LinkBaseURL(host, viaMTLS)
}
