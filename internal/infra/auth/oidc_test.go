package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

type testIdP struct {
	server *httptest.Server
	signer jose.Signer
}

func newTestIdP(t *testing.T) *testIdP {
	t.Helper()

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}

	jwk := jose.JSONWebKey{
		Key:       privKey,
		KeyID:     "test-kid-1",
		Algorithm: string(jose.RS256),
		Use:       "sig",
	}
	pubJWK := jwk.Public()

	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: jwk},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		t.Fatalf("new jose signer: %v", err)
	}

	idp := &testIdP{signer: signer}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":   idp.server.URL,
			"jwks_uri": idp.server.URL + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{
			Keys: []jose.JSONWebKey{pubJWK},
		})
	})

	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (i *testIdP) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	obj, err := i.signer.Sign(payload)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	compact, err := obj.CompactSerialize()
	if err != nil {
		t.Fatalf("compact serialize: %v", err)
	}
	return compact
}

func TestOIDCProvider_ValidateAndDiskCache(t *testing.T) {
	idp := newTestIdP(t)
	cacheFile := filepath.Join(t.TempDir(), "oidc-cache.json")

	ctx := context.Background()
	prov, err := NewOIDCProvider(ctx, OIDCConfig{
		Issuer:      idp.server.URL,
		ClientID:    "combine-web",
		Audiences:   []string{"combine-cli"},
		GroupsClaim: "groups",
		CacheFile:   cacheFile,
	})
	if err != nil {
		t.Fatalf("NewOIDCProvider: %v", err)
	}
	defer prov.Close()

	now := time.Now()
	tok := idp.sign(t, map[string]any{
		"iss":                idp.server.URL,
		"sub":                "user-123",
		"aud":                "combine-cli",
		"preferred_username": "alice",
		"name":               "Alice Example",
		"groups":             []string{"admin", "dev"},
		"iat":                now.Add(-time.Minute).Unix(),
		"exp":                now.Add(time.Hour).Unix(),
	})

	id, err := prov.Validate(ctx, tok)
	if err != nil {
		t.Fatalf("Validate(preferred_username): %v", err)
	}
	if id.Subject != "user-123" || id.Username != "alice" || id.CanonicalName() != "alice" {
		t.Fatalf("unexpected identity: %+v", id)
	}
	if id.Name != "Alice Example" || id.AuthMethod != "oidc" {
		t.Fatalf("unexpected name/method: %+v", id)
	}
	if !slices.Equal(id.Groups, []string{"admin", "dev"}) {
		t.Fatalf("groups = %v, want [admin dev]", id.Groups)
	}

	// Without preferred_username, CanonicalName falls back to sub.
	noPrefTok := idp.sign(t, map[string]any{
		"iss": idp.server.URL,
		"sub": "sub-only-456",
		"aud": "combine-web",
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(time.Hour).Unix(),
	})
	id2, err := prov.Validate(ctx, noPrefTok)
	if err != nil {
		t.Fatalf("Validate(sub fallback): %v", err)
	}
	if id2.CanonicalName() != "sub-only-456" {
		t.Fatalf("CanonicalName = %q, want %q", id2.CanonicalName(), "sub-only-456")
	}

	// Wrong audience rejected.
	badAudTok := idp.sign(t, map[string]any{
		"iss": idp.server.URL,
		"sub": "user-123",
		"aud": "other-app",
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(time.Hour).Unix(),
	})
	if _, err := prov.Validate(ctx, badAudTok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for wrong audience, got %v", err)
	}

	// Expired token rejected.
	expiredTok := idp.sign(t, map[string]any{
		"iss": idp.server.URL,
		"sub": "user-123",
		"aud": "combine-web",
		"iat": now.Add(-2 * time.Hour).Unix(),
		"exp": now.Add(-time.Hour).Unix(),
	})
	if _, err := prov.Validate(ctx, expiredTok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for expired token, got %v", err)
	}

	// Missing sub rejected.
	noSubTok := idp.sign(t, map[string]any{
		"iss": idp.server.URL,
		"aud": "combine-web",
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(time.Hour).Unix(),
	})
	if _, err := prov.Validate(ctx, noSubTok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for missing sub, got %v", err)
	}

	// Verify disk cache permissions (0600) and offline resilience after IdP shutdown.
	info, err := os.Stat(cacheFile)
	if err != nil {
		t.Fatalf("stat cache file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("cache file mode = %o, want 0600", perm)
	}

	issuerURL := idp.server.URL
	idp.server.Close()

	cachedProv, err := NewOIDCProvider(ctx, OIDCConfig{
		Issuer:    issuerURL,
		ClientID:  "combine-web",
		CacheFile: cacheFile,
	})
	if err != nil {
		t.Fatalf("NewOIDCProvider (offline cached): %v", err)
	}
	defer cachedProv.Close()

	cachedID, err := cachedProv.Validate(ctx, noPrefTok)
	if err != nil {
		t.Fatalf("Validate from cached JWKS: %v", err)
	}
	if cachedID.Subject != "sub-only-456" {
		t.Fatalf("cached subject = %q, want %q", cachedID.Subject, "sub-only-456")
	}
}
