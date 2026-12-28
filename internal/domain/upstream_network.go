package domain

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ErrUpstreamValidation indicates invalid upstream sync configuration, SSRF denial, or wildcard rejection.
var ErrUpstreamValidation = errors.New("invalid upstream configuration")

// ErrLFSEndpointUnsupported means that LFS objects cannot be fetched from an
// endpoint with this scheme.
var ErrLFSEndpointUnsupported = errors.New("unsupported LFS endpoint")

// UpstreamNetwork is the network settings for upstreams at one moment.
type UpstreamNetwork interface {
	GitNetwork
	// ProxyURL returns the proxy for a request to u, or nil to connect directly.
	ProxyURL(u *url.URL) (*url.URL, error)
	// ExtraCAs returns the certificates to trust besides the system's, in PEM:
	// those of the file given at startup and those of the settings.
	ExtraCAs() (file, settings string)
	// Key is equal for the same settings.
	Key() [32]byte
}

// ProxySettings says which proxies to use, in the form of the usual environment
// variables.
type ProxySettings struct {
	// HTTPProxy and HTTPSProxy are the proxies for requests to http and https
	// URLs. Empty means none.
	HTTPProxy, HTTPSProxy string
	// NoProxy lists the hosts to connect to directly, separated by commas.
	NoProxy string
	// CGI is set if the process handles a CGI request. HTTPProxy is then
	// refused, because the client may have set it.
	CGI bool
}

// NetworkSystem is the port for what the server's system says about the network,
// and for the certificates that Git reads.
type NetworkSystem interface {
	// EnvironmentProxies returns the proxies that the environment names.
	EnvironmentProxies() ProxySettings
	// ReadCACert returns the content of a certificate file.
	ReadCACert(path string) (string, error)
	// WriteCAFile returns the path of a file with the system's certificates and
	// extra. It is named after its content and never changes, so a running Git
	// keeps what it started with.
	WriteCAFile(extra ...string) (string, error)
}

// HostResolver is the port for looking up the addresses of a host.
type HostResolver interface {
	LookupHost(ctx context.Context, host string) ([]netip.Addr, error)
}

// LFSRemote is the port for the LFS servers of other hosts.
type LFSRemote interface {
	// Connect returns a client for the LFS objects of endpoint, which may be the
	// URL of a repository. Call done after use. The error is
	// ErrLFSEndpointUnsupported if the scheme has no client.
	Connect(endpoint string, net UpstreamNetwork) (client LFSClient, done func(), err error)
}

// CheckPublicHost refuses hosts that are or resolve to a private address. If
// proxied, it accepts hosts that do not resolve.
func CheckPublicHost(ctx context.Context, resolver HostResolver, host string, proxied bool) error {
	if addr, err := netip.ParseAddr(host); err == nil {
		if IsBlockedUpstreamIP(addr) {
			return fmt.Errorf("%w: upstream IP %s is blocked (private/loopback/link-local/CGNAT)", ErrUpstreamValidation, addr)
		}
		return nil
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return fmt.Errorf("%w: upstream host %q is blocked", ErrUpstreamValidation, host)
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := resolver.LookupHost(lookupCtx, host)
	if proxied && (err != nil || len(addrs) == 0) {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%w: resolve upstream host %q: %w", ErrUpstreamValidation, host, err)
	}
	if len(addrs) == 0 {
		return fmt.Errorf("%w: upstream host %q resolved to no addresses", ErrUpstreamValidation, host)
	}
	for _, addr := range addrs {
		if addr = addr.Unmap(); IsBlockedUpstreamIP(addr) {
			return fmt.Errorf("%w: upstream host %q resolves to blocked address %s", ErrUpstreamValidation, host, addr)
		}
	}
	return nil
}

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// IsBlockedUpstreamIP reports whether an upstream may not have this address.
func IsBlockedUpstreamIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		cgnatPrefix.Contains(addr) ||
		// IPv6 addresses that stand for an internal IPv4 address
		addr.Is6() && IsInternalIP(addr.AsSlice())
}
