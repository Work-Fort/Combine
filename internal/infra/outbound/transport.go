// Package outbound connects to upstreams with their network settings.
package outbound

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

// Transport connects to the API host of a forge. Each request uses the network
// settings of that moment.
type Transport struct {
	env domain.ForgeEnv

	mu     sync.Mutex
	key    transportKey
	active *http.Transport
}

// transportKey identifies what a transport was made for.
type transportKey struct {
	settings [sha256.Size]byte
	scheme   string
	host     string
}

// NewTransport returns a transport with connections of its own. It follows the
// network settings of env, and refuses private addresses unless env allows them.
func NewTransport(env domain.ForgeEnv) http.RoundTripper { return &Transport{env: env} }

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	snap, err := t.env.Network(r.Context())
	if err != nil {
		return nil, err
	}
	tr, err := t.transport(snap, r.URL)
	if err != nil {
		return nil, err
	}
	return tr.RoundTrip(r)
}

// transport returns the transport for u. When the settings have changed, it
// makes a new one and closes the idle connections of the old one.
func (t *Transport) transport(snap domain.UpstreamNetwork, u *url.URL) (*http.Transport, error) {
	key := transportKey{settings: snap.Key(), scheme: u.Scheme, host: u.Host}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active != nil && t.key == key {
		return t.active, nil
	}

	proxy, err := snap.ProxyURL(u)
	if err != nil {
		return nil, err
	}
	tlsConfig, err := TLSConfig(snap)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext:           t.dialPublic,
		TLSClientConfig:       tlsConfig,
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
			if !t.env.AllowPrivate {
				if err := domain.CheckPublicHost(ctx, Resolver{}, host, true); err != nil {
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

// dialPublic dials address, unless it is private and that is not allowed.
func (t *Transport) dialPublic(ctx context.Context, netw, address string) (net.Conn, error) {
	dialer := newDialer()
	if !t.env.AllowPrivate {
		// Checked on the resolved address, so DNS rebinding cannot bypass it.
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("parse dial address: %w", err)
			}
			if domain.IsBlockedUpstreamIP(ap.Addr()) {
				return fmt.Errorf("blocked connection to address %s", ap.Addr())
			}
			return nil
		}
	}
	return dialer.DialContext(ctx, netw, address)
}
