package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

type stubValidator struct {
	calls int
	id    auth.Identity
	err   error
}

func (s *stubValidator) Validate(_ context.Context, _ string) (auth.Identity, error) {
	s.calls++
	if s.err != nil {
		return auth.Identity{}, s.err
	}
	return s.id, nil
}

func openTestStore(t *testing.T) domain.Store {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestHTTPAuth_OIDCAndErrors(t *testing.T) {
	st := openTestStore(t)
	v := &stubValidator{
		id: auth.Identity{
			Subject:    "oidc-sub-1",
			Username:   "alice",
			Name:       "Alice",
			Groups:     []string{"admin", "dev"},
			AuthMethod: "oidc",
		},
	}
	ha := NewHTTPAuth(HTTPAuthOptions{OIDCValidator: v, Store: st})

	var gotDomainID *domain.Identity
	var gotAuthID auth.Identity
	handler := ha.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotDomainID = domain.IdentityFromContext(r.Context())
		gotAuthID, _ = auth.IdentityFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	for _, hdr := range []string{"", "ApiKey-v1 secret", "Bearer ", "Basic abc"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("header %q: status = %d, want 401", hdr, rec.Code)
		}
	}
	if v.calls != 0 {
		t.Fatalf("validator calls = %d, want 0", v.calls)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	req.Header.Set("Authorization", "Bearer valid-jwt")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if gotDomainID == nil || gotDomainID.Username != "alice" {
		t.Fatalf("unexpected domain identity: %+v", gotDomainID)
	}
	if !slices.Equal(gotAuthID.Groups, []string{"admin", "dev"}) || gotAuthID.AuthMethod != "oidc" {
		t.Fatalf("unexpected auth identity: %+v", gotAuthID)
	}

	v.err = errors.New("bad jwt")
	reqBad := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	reqBad.Header.Set("Authorization", "Bearer bad-jwt")
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("bad jwt status = %d, want 401", recBad.Code)
	}
}

func TestHTTPAuth_MTLSOnly(t *testing.T) {
	st := openTestStore(t)
	ha := NewHTTPAuth(HTTPAuthOptions{
		Store:         st,
		MTLSOnly:      true,
		MTLSSANSuffix: ".agents.example",
	})

	handler := ha.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := domain.IdentityFromContext(r.Context())
		authID, _ := auth.IdentityFromContext(r.Context())
		_, _ = w.Write([]byte(id.Username + "|" + authID.AuthMethod))
	}))

	// Missing TLS state -> 401.
	reqNoTLS := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	recNoTLS := httptest.NewRecorder()
	handler.ServeHTTP(recNoTLS, reqNoTLS)
	if recNoTLS.Code != http.StatusUnauthorized {
		t.Fatalf("no TLS status = %d, want 401", recNoTLS.Code)
	}

	// Valid verified chain with matching DNS SAN -> 200 and agent identity auto-provisioned.
	reqTLS := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	reqTLS.TLS = &tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{
			{
				{
					Subject:  pkix.Name{CommonName: "ignored"},
					DNSNames: []string{"agent-builder.agents.example"},
				},
			},
		},
	}
	recTLS := httptest.NewRecorder()
	handler.ServeHTTP(recTLS, reqTLS)
	if recTLS.Code != http.StatusOK || recTLS.Body.String() != "agent-builder|mtls" {
		t.Fatalf("mTLS got status=%d body=%q, want 200 agent-builder|mtls", recTLS.Code, recTLS.Body.String())
	}
}

func TestHTTPAuth_TokenRoutesAndGitHTTP(t *testing.T) {
	st := openTestStore(t)
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	logger := log.Default()
	be := backend.New(context.Background(), st, backend.BackendConfig{
		Ports:   testports.WithRepos(cfg.DataPath, cfg.DataPath+"/repos"),
		DataDir: cfg.DataPath,
	}, logger)

	v := &stubValidator{
		id: auth.Identity{
			Subject:    "oidc-alice",
			Username:   "alice",
			Name:       "Alice",
			AuthMethod: "oidc",
		},
	}
	ha := NewHTTPAuth(HTTPAuthOptions{OIDCValidator: v, Store: st})

	ctx := context.Background()
	ctx = config.WithContext(ctx, cfg)
	ctx = backend.WithContext(ctx, be)
	ctx = domain.WithStoreContext(ctx, st)
	ctx = log.WithContext(ctx, logger)
	router := NewRouter(ctx, ha)

	// 1. Create a cbk_ token using OIDC JWT.
	bodyBytes, _ := json.Marshal(map[string]any{
		"name":            "ci-runner",
		"scopes":          []string{"repo:read", "repo:write"},
		"expires_in_days": 7,
	})
	createReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/user/tokens", bytes.NewReader(bodyBytes))
	createReq.Header.Set("Authorization", "Bearer oidc-jwt")
	createRec := httptest.NewRecorder()
	router.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/user/tokens status = %d, body = %s", createRec.Code, createRec.Body.String())
	}

	var created struct {
		ID        int64    `json:"id"`
		Name      string   `json:"name"`
		KeyPrefix string   `json:"key_prefix"`
		Scopes    []string `json:"scopes"`
		Token     string   `json:"token"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create token: %v", err)
	}
	if !auth.IsAPIKey(created.Token) || created.Name != "ci-runner" || !slices.Equal(created.Scopes, []string{"repo:read", "repo:write"}) {
		t.Fatalf("unexpected token response: %+v", created)
	}

	// 2. Scoped cbk_ without key:manage cannot access /api/v1/user/tokens (403),
	//    but can access /api/v1/repos (200), and OIDC caller can list tokens.
	deniedListReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/user/tokens", nil)
	deniedListReq.Header.Set("Authorization", "Bearer "+created.Token)
	deniedListRec := httptest.NewRecorder()
	router.ServeHTTP(deniedListRec, deniedListReq)
	if deniedListRec.Code != http.StatusForbidden {
		t.Fatalf("GET /api/v1/user/tokens with repo-only cbk_ status = %d, want 403", deniedListRec.Code)
	}

	reposReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	reposReq.Header.Set("Authorization", "Bearer "+created.Token)
	reposRec := httptest.NewRecorder()
	router.ServeHTTP(reposRec, reposReq)
	if reposRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/repos with cbk_ status = %d, body = %s", reposRec.Code, reposRec.Body.String())
	}

	listReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/user/tokens", nil)
	listReq.Header.Set("Authorization", "Bearer oidc-jwt")
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/user/tokens status = %d, body = %s", listRec.Code, listRec.Body.String())
	}
	if bytes.Contains(listRec.Body.Bytes(), []byte(created.Token)) {
		t.Fatal("plaintext token must never appear in list response")
	}

	// 3. Test Git HTTP Basic and Bearer cbk_ authentication.
	gitCtx := WithHTTPAuthContext(ctx, ha)
	gitBasicReq := httptest.NewRequestWithContext(gitCtx, http.MethodGet, "/repo.git/info/refs", nil)
	gitBasicReq.SetBasicAuth("alice", created.Token)
	ident, authID, err := authenticate(gitBasicReq)
	if err != nil || ident.Username != "alice" || authID.AuthMethod != "apikey" {
		t.Fatalf("Git HTTP Basic cbk_ failed: ident=%+v authID=%+v err=%v", ident, authID, err)
	}

	gitBearerReq := httptest.NewRequestWithContext(gitCtx, http.MethodGet, "/repo.git/info/refs", nil)
	gitBearerReq.Header.Set("Authorization", "Bearer "+created.Token)
	ident2, authID2, err := authenticate(gitBearerReq)
	if err != nil || ident2.Username != "alice" || !slices.Equal(authID2.Scopes, []string{"repo:read", "repo:write"}) {
		t.Fatalf("Git HTTP Bearer cbk_ failed: ident=%+v authID=%+v err=%v", ident2, authID2, err)
	}

	// 4. Revoke the token and verify it is rejected immediately.
	delReq := httptest.NewRequestWithContext(context.Background(), http.MethodDelete, fmt.Sprintf("/api/v1/user/tokens/%d", created.ID), nil)
	delReq.Header.Set("Authorization", "Bearer oidc-jwt")
	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/user/tokens/%d status = %d", created.ID, delRec.Code)
	}

	listAfterReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	listAfterReq.Header.Set("Authorization", "Bearer "+created.Token)
	listAfterRec := httptest.NewRecorder()
	router.ServeHTTP(listAfterRec, listAfterReq)
	if listAfterRec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cbk_ status = %d, want 401", listAfterRec.Code)
	}

	// 5. Expired cbk_ key rejected.
	expPlain, expPrefix, expHash, err := auth.GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey: %v", err)
	}
	identObj, err := st.GetIdentityByUsername(ctx, "alice")
	if err != nil {
		t.Fatalf("GetIdentityByUsername: %v", err)
	}
	past := time.Now().UTC().Add(-time.Hour)
	if _, err := st.CreateAPIKey(ctx, &domain.APIKey{
		IdentityID: identObj.ID,
		Name:       "expired",
		KeyPrefix:  expPrefix,
		KeyHash:    expHash,
		ExpiresAt:  &past,
	}); err != nil {
		t.Fatalf("CreateAPIKey expired: %v", err)
	}
	expReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/user/tokens", nil)
	expReq.Header.Set("Authorization", "Bearer "+expPlain)
	expRec := httptest.NewRecorder()
	router.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusUnauthorized {
		t.Fatalf("expired cbk_ status = %d, want 401", expRec.Code)
	}

	// Keep mux import referenced cleanly if routes expand.
	_ = mux.Vars
}
