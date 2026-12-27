package domain

import (
	"context"
	"net/netip"
	"net/url"

	"golang.org/x/net/http/httpproxy"
)

// UpstreamRoute says how to reach upstreams at one moment.
type UpstreamRoute interface {
	// Key is equal for routes with the same settings.
	Key() [32]byte
	// ProxyURL returns the proxy for a request to u, or nil to connect
	// directly.
	ProxyURL(u *url.URL) (*url.URL, error)
	// CACerts returns the PEM certificates to trust besides the system's: those
	// of the operator's file, and those of the saved settings.
	CACerts() (file, saved string)
}

// UpstreamAPIAccess says how requests to the API of a forge connect.
type UpstreamAPIAccess struct {
	// Route returns the route of this moment. It is asked for each request.
	Route func(ctx context.Context) (UpstreamRoute, error)
	// CheckAddr refuses an address that must not be dialed. It gets the
	// resolved one, right before connecting. If nil, every address is fine.
	CheckAddr func(addr netip.Addr) error
	// CheckHost refuses a host that must not be reached through a proxy, where
	// only the proxy is dialed. If nil, every host is fine.
	CheckHost func(ctx context.Context, host string) error
}

// UpstreamHTTP connects to upstreams over HTTP.
type UpstreamHTTP interface {
	// EnvironmentProxies returns the proxies that the environment of the process
	// names.
	EnvironmentProxies() httpproxy.Config
	// Transport reaches any upstream on a route. Call done after the last
	// request.
	Transport(route UpstreamRoute) (t HTTPTransport, done func(), err error)
	// APITransport reaches the API of a forge, with connections of its own.
	APITransport(access UpstreamAPIAccess) HTTPTransport
}
