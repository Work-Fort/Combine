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
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

type testIdP struct {
	server *httptest.Server
	signer jose.Signer
	keys   jose.JSONWebKeySet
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

	idp := &testIdP{signer: signer, keys: jose.JSONWebKeySet{Keys: []jose.JSONWebKey{pubJWK}}}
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
		_ = json.NewEncoder(w).Encode(idp.keys)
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

// keyServer serves the signing keys of idp at a URL of its own.
func (i *testIdP) keyServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/keys" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(i.keys)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func claimsFor(issuer, audience string) map[string]any {
	return map[string]any{
		"iss": issuer, "sub": "user-1", "aud": audience,
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}
}

func newTestProvider(t *testing.T, cfg OIDCConfig) *OIDCProvider {
	t.Helper()
	cfg.ClientID = "combine"
	p, err := NewOIDCProvider(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestOIDCProvider_ExplicitKeyURL(t *testing.T) {
	idp := newTestIdP(t)
	keys := idp.keyServer(t)

	// The issuer is reachable, so that any contact is noticed.
	var contacts atomic.Int32
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		contacts.Add(1)
		http.Error(w, "unexpected", http.StatusTeapot)
	}))
	defer issuer.Close()
	p := newTestProvider(t, OIDCConfig{Issuer: issuer.URL, JWKSURL: keys.URL + "/keys"})

	if _, err := p.Validate(t.Context(), idp.sign(t, claimsFor(issuer.URL, "combine"))); err != nil {
		t.Errorf("valid token: %v", err)
	}
	if err := p.refresh(t.Context()); err != nil {
		t.Errorf("refresh: %v", err)
	}
	for name, token := range map[string]string{
		"issuer":         idp.sign(t, claimsFor(keys.URL, "combine")),
		"trailing slash": idp.sign(t, claimsFor(issuer.URL+"/", "combine")),
		"audience":       idp.sign(t, claimsFor(issuer.URL, "other")),
		"signature":      newTestIdP(t).sign(t, claimsFor(issuer.URL, "combine")),
	} {
		if _, err := p.Validate(t.Context(), token); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("wrong %s: err = %v, want ErrInvalidToken", name, err)
		}
	}
	if n := contacts.Load(); n != 0 {
		t.Errorf("the issuer was contacted %d times", n)
	}

	t.Run("issuer unreachable", func(t *testing.T) {
		issuer.Close()
		p := newTestProvider(t, OIDCConfig{Issuer: issuer.URL, JWKSURL: keys.URL + "/keys"})
		if _, err := p.Validate(t.Context(), idp.sign(t, claimsFor(issuer.URL, "combine"))); err != nil {
			t.Errorf("valid token: %v", err)
		}
	})
	t.Run("issuer ending in a slash matches exactly", func(t *testing.T) {
		p := newTestProvider(t, OIDCConfig{Issuer: issuer.URL + "/", JWKSURL: keys.URL + "/keys"})
		if _, err := p.Validate(t.Context(), idp.sign(t, claimsFor(issuer.URL+"/", "combine"))); err != nil {
			t.Errorf("valid token: %v", err)
		}
		if _, err := p.Validate(t.Context(), idp.sign(t, claimsFor(issuer.URL, "combine"))); err == nil {
			t.Error("accepted an issuer without the slash")
		}
	})
	t.Run("invalid URL", func(t *testing.T) {
		for _, raw := range []string{"/keys", "ftp://host/keys", "http://"} {
			if _, err := NewOIDCProvider(t.Context(), OIDCConfig{Issuer: issuer.URL, JWKSURL: raw}); err == nil {
				t.Errorf("accepted %q", raw)
			}
		}
	})
}

func TestOIDCProvider_CacheOfAnotherSource(t *testing.T) {
	idp := newTestIdP(t)
	keys := idp.keyServer(t)
	for name, c := range map[string]struct {
		writer, reader OIDCConfig
		usable         bool
	}{
		"same key URL": {
			OIDCConfig{Issuer: "http://a", JWKSURL: keys.URL + "/keys"},
			OIDCConfig{Issuer: "http://a", JWKSURL: keys.URL + "/keys"},
			true,
		},
		"other issuer": {
			OIDCConfig{Issuer: "http://a", JWKSURL: keys.URL + "/keys"},
			OIDCConfig{Issuer: "http://b", JWKSURL: keys.URL + "/keys"},
			false,
		},
		"other key URL": {
			OIDCConfig{Issuer: "http://a", JWKSURL: keys.URL + "/keys"},
			OIDCConfig{Issuer: "http://a", JWKSURL: keys.URL + "/other"},
			false,
		},
		"key URL removed": {
			OIDCConfig{Issuer: idp.server.URL, JWKSURL: keys.URL + "/keys"},
			OIDCConfig{Issuer: idp.server.URL},
			false,
		},
		"key URL added": {
			OIDCConfig{Issuer: idp.server.URL},
			OIDCConfig{Issuer: idp.server.URL, JWKSURL: idp.server.URL + "/jwks"},
			false,
		},
		"same discovery": {
			OIDCConfig{Issuer: idp.server.URL},
			OIDCConfig{Issuer: idp.server.URL},
			true,
		},
		"discovery with another issuer": {
			OIDCConfig{Issuer: idp.server.URL},
			OIDCConfig{Issuer: "http://b"},
			false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			c.writer.CacheFile = filepath.Join(t.TempDir(), "cache.json")
			newTestProvider(t, c.writer)
			// Only the cache is under test, so don't fetch anything.
			p := &OIDCProvider{cfg: c.reader}
			p.cfg.CacheFile = c.writer.CacheFile
			if err := p.loadCache(); err != nil {
				t.Fatal(err)
			}
			if p.hasKeys() != c.usable {
				t.Errorf("cached keys used = %t, want %t", p.hasKeys(), c.usable)
			}
		})
	}
}

// Issuer is exactly what accepted tokens carry, whatever slash the configuration
// has.
func TestOIDCProvider_Issuer(t *testing.T) {
	idp := newTestIdP(t)
	url := idp.server.URL
	for name, c := range map[string]struct {
		cfg  OIDCConfig
		want string
	}{
		"discovery":                {OIDCConfig{Issuer: url}, url},
		"discovery, ends in slash": {OIDCConfig{Issuer: url + "/"}, url},
		"key URL":                  {OIDCConfig{Issuer: url, JWKSURL: url + "/jwks"}, url},
		"key URL, ends in slash":   {OIDCConfig{Issuer: url + "/", JWKSURL: url + "/jwks"}, url + "/"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newTestProvider(t, c.cfg)
			if p.Issuer() != c.want {
				t.Errorf("Issuer = %q, want %q", p.Issuer(), c.want)
			}
			for _, iss := range []string{url, url + "/"} {
				_, err := p.Validate(t.Context(), idp.sign(t, claimsFor(iss, "combine")))
				if (err == nil) != (iss == p.Issuer()) {
					t.Errorf("token with issuer %q: %v", iss, err)
				}
			}
		})
	}
}
