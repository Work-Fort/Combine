package domain

import (
	"strings"
	"testing"
)

func TestGenerateAndHashAPIKey(t *testing.T) {
	k1, p1, h1, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey 1: %v", err)
	}
	k2, p2, h2, err := GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey 2: %v", err)
	}

	if !IsAPIKey(k1) || !strings.HasPrefix(k1, APIKeyPrefix) {
		t.Fatalf("key %q missing cbk_ prefix", k1)
	}
	if IsAPIKey("not_a_key") {
		t.Fatal("IsAPIKey returned true for non-cbk_ string")
	}
	if p1 != k1[:12] || len(p1) != 12 {
		t.Fatalf("prefix = %q, want %q", p1, k1[:12])
	}
	if len(h1) != 64 || h1 != HashAPIKey(k1) {
		t.Fatalf("hash mismatch: %q vs %q", h1, HashAPIKey(k1))
	}
	if k1 == k2 || p1 == p2 || h1 == h2 {
		t.Fatal("expected unique generated keys")
	}
}
