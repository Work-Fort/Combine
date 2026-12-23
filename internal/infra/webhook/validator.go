package webhook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Work-Fort/Combine/internal/config"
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

	blocked := isPrivateOrInternalIP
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
		if isPrivateOrInternalIP(ip) {
			return ErrPrivateIP
		}
		return nil
	}

	// Resolve hostname to IP addresses
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, hostname)
	if err != nil {
		return fmt.Errorf("%w: cannot resolve hostname: %v", ErrInvalidURL, err)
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

// isBlockedForInternalHost is isPrivateOrInternalIP for allowed internal hosts.
// It only lets private networks (RFC 1918, fc00::/7 and 100.64.0.0/10) through.
func isBlockedForInternalHost(ip net.IP) bool {
	if slices.ContainsFunc(metadataIPs, ip.Equal) || awsServices.Contains(ip) {
		return true
	}
	ip4 := ip.To4()
	shared := ip4 != nil && ip4[0] == 100 && ip4[1]&0xc0 == 64
	return !ip.IsPrivate() && !shared && isPrivateOrInternalIP(ip)
}

// isPrivateOrInternalIP checks if an IP address is private, internal, or reserved.
func isPrivateOrInternalIP(ip net.IP) bool {
	// Loopback addresses (127.0.0.0/8, ::1)
	if ip.IsLoopback() {
		return true
	}

	// Link-local addresses (169.254.0.0/16, fe80::/10)
	// This blocks AWS/GCP/Azure metadata services
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}

	// Private addresses (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, fc00::/7)
	if ip.IsPrivate() {
		return true
	}

	// Unspecified addresses (0.0.0.0, ::)
	if ip.IsUnspecified() {
		return true
	}

	// Multicast addresses
	if ip.IsMulticast() {
		return true
	}

	// IPv6 addresses that stand for an IPv4 address
	if ip.To4() == nil && len(ip) == net.IPv6len {
		switch {
		case bytes.HasPrefix(ip, []byte{0x00, 0x64, 0xff, 0x9b, 0, 0, 0, 0, 0, 0, 0, 0}), // NAT64, 64:ff9b::/96
			bytes.HasPrefix(ip, make([]byte, 12)): // IPv4-compatible, ::/96
			return isPrivateOrInternalIP(net.IPv4(ip[12], ip[13], ip[14], ip[15]))
		case ip[0] == 0x20 && ip[1] == 0x02: // 6to4, 2002::/16
			return isPrivateOrInternalIP(net.IPv4(ip[2], ip[3], ip[4], ip[5]))
		case bytes.HasPrefix(ip, []byte{0x00, 0x64, 0xff, 0x9b, 0, 1}), // local NAT64, 64:ff9b:1::/48
			bytes.HasPrefix(ip, []byte{0x20, 0x01, 0, 0}): // Teredo, 2001::/32
			return true
		}
	}

	// Additional checks for IPv4
	if ip4 := ip.To4(); ip4 != nil {
		// 0.0.0.0/8 (current network)
		if ip4[0] == 0 {
			return true
		}
		// 100.64.0.0/10 (Shared Address Space)
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		// 192.0.0.0/24 (IETF Protocol Assignments)
		if ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 0 {
			return true
		}
		// 192.0.2.0/24 (TEST-NET-1)
		if ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 2 {
			return true
		}
		// 198.18.0.0/15 (benchmarking)
		if ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19) {
			return true
		}
		// 198.51.100.0/24 (TEST-NET-2)
		if ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100 {
			return true
		}
		// 203.0.113.0/24 (TEST-NET-3)
		if ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113 {
			return true
		}
		// 224.0.0.0/4 (Multicast - already handled by IsMulticast)
		// 240.0.0.0/4 (Reserved for future use)
		if ip4[0] >= 240 {
			return true
		}
		// 255.255.255.255/32 (Broadcast)
		if ip4[0] == 255 && ip4[1] == 255 && ip4[2] == 255 && ip4[3] == 255 {
			return true
		}
	}

	return false
}

// ValidateIPBeforeDial validates an IP address before establishing a connection.
// This is used to prevent DNS rebinding attacks.
func ValidateIPBeforeDial(ip net.IP) error {
	if isPrivateOrInternalIP(ip) {
		return ErrPrivateIP
	}
	return nil
}
