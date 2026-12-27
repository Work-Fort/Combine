package domain

import (
	"net/netip"
	"testing"
)

func TestIsBlockedUpstreamIP(t *testing.T) {
	for addr, want := range map[string]bool{
		"140.82.112.3":         false,
		"2606:4700:4700::1111": false,
		"64:ff9b::808:808":     false,
		"10.9.9.9":             true,
		"100.64.0.2":           true,
		"::ffff:10.9.9.9":      true,
		"64:ff9b::a9fe:a9fe":   true, // NAT64 of 169.254.169.254
		"2002:a09:909::1":      true, // 6to4 of 10.9.9.9
		"::7f00:1":             true, // IPv4-compatible 127.0.0.1
	} {
		if got := IsBlockedUpstreamIP(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: blocked = %v, want %v", addr, got, want)
		}
	}
}
