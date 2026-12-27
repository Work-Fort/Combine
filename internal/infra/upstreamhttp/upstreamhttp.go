// Package upstreamhttp connects to upstreams over HTTP, through the proxies and
// with the certificates that a route names.
package upstreamhttp

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"os"

	"golang.org/x/net/http/httpproxy"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Connector implements domain.UpstreamHTTP.
type Connector struct{}

var _ domain.UpstreamHTTP = Connector{}

// EnvironmentProxies implements domain.UpstreamHTTP.
func (Connector) EnvironmentProxies() httpproxy.Config {
	proxies := *httpproxy.FromEnvironment()
	// Not a Go convention, but git honors it.
	all := os.Getenv("all_proxy")
	if all == "" {
		all = os.Getenv("ALL_PROXY")
	}
	if proxies.HTTPProxy == "" {
		proxies.HTTPProxy = all
	}
	if proxies.HTTPSProxy == "" {
		proxies.HTTPSProxy = all
	}
	return proxies
}

// Transport implements domain.UpstreamHTTP.
func (Connector) Transport(route domain.UpstreamRoute) (domain.HTTPTransport, func(), error) {
	cfg, err := tlsConfig(route)
	if err != nil {
		return nil, nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	tr.Proxy = func(r *http.Request) (*url.URL, error) { return route.ProxyURL(r.URL) }
	return tr, tr.CloseIdleConnections, nil
}

// APITransport implements domain.UpstreamHTTP.
func (Connector) APITransport(access domain.UpstreamAPIAccess) domain.HTTPTransport {
	return &apiTransport{access: access}
}

// tlsConfig returns a client configuration that trusts the system's certificates
// and the extra ones.
func tlsConfig(route domain.UpstreamRoute) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	file, saved := route.CACerts()
	if file == "" && saved == "" {
		return cfg, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if file != "" && !pool.AppendCertsFromPEM([]byte(file)) {
		return nil, errors.New("the file given by --upstream-ca-cert holds no certificates")
	}
	pool.AppendCertsFromPEM([]byte(saved))
	cfg.RootCAs = pool
	return cfg, nil
}
