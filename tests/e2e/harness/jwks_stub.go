package harness

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jwt"
)

// StartJWKSStub starts an HTTP server that serves OIDC discovery and JWKS
// endpoints. It returns the listener address, a stop function, and a signJWT
// function that creates signed OIDC JWTs with the stub's private key.
func StartJWKSStub() (addr string, stop func(), signJWT func(id, username, displayName, userType string) string) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic("generate RSA key: " + err.Error())
	}

	rsaJWK, err := jwk.FromRaw(privKey)
	if err != nil {
		panic("jwk from raw: " + err.Error())
	}
	_ = rsaJWK.Set(jwk.KeyIDKey, "test-key-1")
	_ = rsaJWK.Set(jwk.AlgorithmKey, jwa.RS256)

	pubJWK, err := jwk.PublicKeyOf(rsaJWK)
	if err != nil {
		panic("public key of: " + err.Error())
	}
	_ = pubJWK.Set(jwk.KeyIDKey, "test-key-1")
	_ = pubJWK.Set(jwk.AlgorithmKey, jwa.RS256)

	pubSet := jwk.NewSet()
	_ = pubSet.AddKey(pubJWK)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("listen: " + err.Error())
	}
	addr = ln.Addr().String()
	issuer := "http://" + addr

	mux := http.NewServeMux()

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":   issuer,
			"jwks_uri": issuer + "/jwks",
		})
	})

	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pubSet)
	})

	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)

	stop = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}

	signJWT = func(id, username, displayName, userType string) string {
		now := time.Now()
		b := jwt.NewBuilder().
			Subject(id).
			Issuer(issuer).
			Audience([]string{"combine"}).
			IssuedAt(now).
			Expiration(now.Add(1 * time.Hour))
		// Empty claims are left out, as in Pocket ID's access tokens.
		for claim, value := range map[string]string{"preferred_username": username, "name": displayName, "type": userType} {
			if value != "" {
				b = b.Claim(claim, value)
			}
		}
		tok, err := b.Build()
		if err != nil {
			panic("build JWT: " + err.Error())
		}

		signed, err := jwt.Sign(tok, jwt.WithKey(jwa.RS256, rsaJWK))
		if err != nil {
			panic("sign JWT: " + err.Error())
		}
		return string(signed)
	}

	return addr, stop, signJWT
}
