package domain

import (
	"context"
	"net/url"
	"strings"
)

// ServerSettings are what the API, SSH, jobs and metrics need from the settings
// that the server started with. cmd fills them in; nothing else of the settings
// file reaches these adapters.
type ServerSettings struct {
	HTTP  HTTPSettings
	SSH   SSHSettings
	LFS   LFSSettings
	Stats struct{ ListenAddr string }
	// Debug and Verbose log more.
	Debug, Verbose bool
}

// HTTPSettings are the settings of the HTTP listeners.
type HTTPSettings struct {
	ListenAddr string
	PublicURL  string
	// InternalURLs are further base URLs at which clients reach the server.
	InternalURLs []string
	// MTLSPublicURL is the base URL of the mTLS listener. It may be empty.
	MTLSPublicURL string
	// These are for requests from other origins.
	AllowedHeaders, AllowedOrigins, AllowedMethods []string
}

// SSHSettings are the settings of the SSH listener.
type SSHSettings struct {
	ListenAddr  string
	PublicURL   string
	HostKeyPath string
	// MaxTimeout and IdleTimeout are in seconds. 0 means none.
	MaxTimeout, IdleTimeout int
}

// LFSSettings say how Git LFS is served.
type LFSSettings struct{ Enabled, SSHEnabled bool }

var serverSettingsContextKey = &contextKey{"server-settings"}

// ServerSettingsContextKey is for a context that values are set in, like that of SSH.
func ServerSettingsContextKey() any { return serverSettingsContextKey }

// WithServerSettings returns a copy of ctx with s attached.
func WithServerSettings(ctx context.Context, s ServerSettings) context.Context {
	return context.WithValue(ctx, serverSettingsContextKey, s)
}

// ServerSettingsFromContext returns the settings in ctx, or empty ones.
func ServerSettingsFromContext(ctx context.Context) ServerSettings {
	s, _ := ctx.Value(serverSettingsContextKey).(ServerSettings)
	return s
}

// LinkBaseURL returns the base URL for links in the response to a request with
// this Host header. Requests on the mTLS listener get the mTLS public URL when
// one is set. Otherwise the first internal URL with the address of host wins,
// then the public URL. fallback reports an mTLS request that got the public
// URL, which mTLS clients usually cannot use.
func (c HTTPSettings) LinkBaseURL(host string, viaMTLS bool) (base string, fallback bool) {
	if viaMTLS && c.MTLSPublicURL != "" {
		return c.MTLSPublicURL, false
	}
	base, internal := c.internalURL(host)
	if internal {
		return base, false
	}
	return base, viaMTLS
}

// internalURL returns the first internal URL with the address of host, or else
// the public URL, and whether it is an internal one.
func (c HTTPSettings) internalURL(host string) (string, bool) {
	for _, internal := range c.InternalURLs {
		u, err := url.Parse(internal)
		if err == nil && urlAddress(u.Scheme, u.Host) == urlAddress(u.Scheme, host) {
			return internal, true
		}
	}
	return c.PublicURL, false
}

// urlAddress normalizes a host with an optional port for comparison.
func urlAddress(scheme, host string) string {
	u := url.URL{Host: host}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return strings.ToLower(u.Hostname()) + " " + port
}
