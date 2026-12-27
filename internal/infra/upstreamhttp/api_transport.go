package upstreamhttp

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"syscall"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// apiTransport connects to the API host of a forge. Each request uses the network
// settings of that moment.
type apiTransport struct {
	access domain.UpstreamAPIAccess

	mu     sync.Mutex
	key    apiTransportKey
	active *http.Transport
}

// apiTransportKey identifies what a transport was made for.
type apiTransportKey struct {
	settings [sha256.Size]byte
	scheme   string
	host     string
}

// RoundTrip implements http.RoundTripper.
func (t *apiTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	route, err := t.access.Route(r.Context())
	if err != nil {
		return nil, err
	}
	tr, err := t.transport(route, r.URL)
	if err != nil {
		return nil, err
	}
	return tr.RoundTrip(r)
}

// transport returns the transport for u. When the settings have changed, it
// makes a new one and closes the idle connections of the old one.
func (t *apiTransport) transport(route domain.UpstreamRoute, u *url.URL) (*http.Transport, error) {
	key := apiTransportKey{settings: route.Key(), scheme: u.Scheme, host: u.Host}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active != nil && t.key == key {
		return t.active, nil
	}

	proxy, err := route.ProxyURL(u)
	if err != nil {
		return nil, err
	}
	tlsCfg, err := tlsConfig(route)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext:           t.dialPublic,
		TLSClientConfig:       tlsCfg,
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
		// Only the proxy is dialed, which may have a private address. So check
		// the host behind it instead.
		host := u.Hostname()
		tr.DialContext = func(ctx context.Context, netw, address string) (net.Conn, error) {
			if t.access.CheckHost != nil {
				if err := t.access.CheckHost(ctx, host); err != nil {
					return nil, err
				}
			}
			return newDialer().DialContext(ctx, netw, address)
		}
	}
	if t.active != nil {
		t.active.CloseIdleConnections()
	}
	t.key, t.active = key, tr
	return tr, nil
}

func newDialer() *net.Dialer {
	return &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
}

// dialPublic dials address, unless the access refuses it.
func (t *apiTransport) dialPublic(ctx context.Context, netw, address string) (net.Conn, error) {
	dialer := newDialer()
	if t.access.CheckAddr != nil {
		// Checked on the resolved address, so DNS rebinding cannot bypass it.
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("parse dial address: %w", err)
			}
			return t.access.CheckAddr(ap.Addr())
		}
	}
	return dialer.DialContext(ctx, netw, address)
}
