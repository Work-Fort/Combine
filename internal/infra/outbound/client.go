package outbound

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Resolver is the domain.HostResolver of the system.
type Resolver struct{}

var _ domain.HostResolver = Resolver{}

// LookupHost implements domain.HostResolver.
func (Resolver) LookupHost(ctx context.Context, host string) ([]netip.Addr, error) {
	found, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	addrs := make([]netip.Addr, 0, len(found))
	for _, ia := range found {
		if addr, ok := netip.AddrFromSlice(ia.IP); ok {
			addrs = append(addrs, addr)
		}
	}
	return addrs, nil
}

// TLSConfig returns a client configuration that trusts the system's certificates
// and the extra ones.
func TLSConfig(n domain.UpstreamNetwork) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	file, settings := n.ExtraCAs()
	if file == "" && settings == "" {
		return cfg, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if file != "" && !pool.AppendCertsFromPEM([]byte(file)) {
		return nil, errors.New("the file given by --upstream-ca-cert holds no certificates")
	}
	pool.AppendCertsFromPEM([]byte(settings))
	cfg.RootCAs = pool
	return cfg, nil
}

// HTTPClient returns a client for requests to any upstream. Call its
// CloseIdleConnections when done.
func HTTPClient(n domain.UpstreamNetwork) (*http.Client, error) {
	cfg, err := TLSConfig(n)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	tr.Proxy = func(r *http.Request) (*url.URL, error) { return n.ProxyURL(r.URL) }
	return &http.Client{Transport: tr}, nil
}
