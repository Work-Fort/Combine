package webhook

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
)

var (
	// ErrInvalidScheme is returned when the webhook URL scheme is not http or https.
	ErrInvalidScheme = errors.New("webhook URL must use http or https scheme")
	// ErrPrivateIP is returned when the webhook URL resolves to a private IP address.
	ErrPrivateIP = errors.New("webhook URL cannot resolve to private or internal IP addresses")
	// ErrInternalScheme is returned when the webhook URL names an allowed internal host without https.
	ErrInternalScheme = errors.New("webhook URL for an internal host must use https")
	// ErrInvalidURL is returned when the webhook URL is invalid.
	ErrInvalidURL = errors.New("invalid webhook URL")
)

// ValidateWebhookURL validates that a webhook URL is safe to use.
// It checks:
// - URL is properly formatted
// - Scheme is http or https
// - Hostname does not resolve to private/internal IP addresses. Hosts in
// webhook.internal_hosts may resolve to private ones, but need https.
// - Hostname is not localhost or similar.
func ValidateWebhookURL(ctx context.Context, rawURL string) error {
	if rawURL == "" {
		return ErrInvalidURL
	}

	// Parse the URL
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}

	// Check scheme
	if u.Scheme != "http" && u.Scheme != "https" {
		return ErrInvalidScheme
	}

	// Extract hostname (without port)
	hostname := u.Hostname()
	if hostname == "" {
		return fmt.Errorf("%w: missing hostname", ErrInvalidURL)
	}

	blocked := domain.IsInternalIP
	if isInternalHost(ctx, hostname) {
		if u.Scheme != "https" {
			return ErrInternalScheme
		}
		blocked = isBlockedForInternalHost
	}

	// Check for localhost variations
	if isLocalhost(hostname) {
		return ErrPrivateIP
	}

	// If it's an IP address, validate it directly
	if ip := net.ParseIP(hostname); ip != nil {
		if domain.IsInternalIP(ip) {
			return ErrPrivateIP
		}
		return nil
	}

	// Resolve hostname to IP addresses
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, hostname)
	if err != nil {
		return fmt.Errorf("%w: cannot resolve hostname: %w", ErrInvalidURL, err)
	}

	// Check all resolved IPs
	if slices.ContainsFunc(ips, func(a net.IPAddr) bool { return blocked(a.IP) }) {
		return ErrPrivateIP
	}

	return nil
}

// isLocalhost checks if the hostname is localhost or similar.
func isLocalhost(hostname string) bool {
	hostname = strings.ToLower(hostname)
	return hostname == "localhost" ||
		hostname == "localhost.localdomain" ||
		strings.HasSuffix(hostname, ".localhost")
}

// isInternalHost reports whether the operator listed hostname in
// webhook.internal_hosts. Only ASCII names match: the transport dials the IDNA
// form of a name, and Unicode case folding ("İ" to "i") would let a different
// domain match a listed one.
func isInternalHost(ctx context.Context, hostname string) bool {
	for i := 0; i < len(hostname); i++ {
		if hostname[i] >= utf8.RuneSelf {
			return false
		}
	}
	cfg := config.FromContext(ctx)
	return cfg != nil && slices.Contains(cfg.Webhook.InternalHosts, strings.ToLower(hostname))
}

// metadataIPs are the cloud metadata services within the private ranges. The
// others are link-local.
var metadataIPs = []net.IP{
	net.ParseIP("fd00:ec2::254"),   // AWS
	net.ParseIP("fd20:ce::254"),    // Google Cloud
	net.ParseIP("100.100.100.200"), // Alibaba Cloud
}

// awsServices holds AWS's instance services inside fc00::/7: metadata at
// fd00:ec2::254, but also EKS Pod Identity at fd00:ec2::23, which serves
// credentials.
var awsServices = func() *net.IPNet {
	_, n, err := net.ParseCIDR("fd00:ec2::/32")
	if err != nil {
		panic(err)
	}
	return n
}()

// isBlockedForInternalHost is domain.IsInternalIP for allowed internal hosts.
// It only lets private networks (RFC 1918, fc00::/7 and 100.64.0.0/10) through.
func isBlockedForInternalHost(ip net.IP) bool {
	if slices.ContainsFunc(metadataIPs, ip.Equal) || awsServices.Contains(ip) {
		return true
	}
	ip4 := ip.To4()
	shared := ip4 != nil && ip4[0] == 100 && ip4[1]&0xc0 == 64
	return !ip.IsPrivate() && !shared && domain.IsInternalIP(ip)
}

// ValidateIPBeforeDial validates an IP address before establishing a connection.
// This is used to prevent DNS rebinding attacks.
func ValidateIPBeforeDial(ip net.IP) error {
	if domain.IsInternalIP(ip) {
		return ErrPrivateIP
	}
	return nil
}
