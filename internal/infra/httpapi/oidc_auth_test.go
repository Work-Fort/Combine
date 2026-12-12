package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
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

type inMemoryIdentityStore struct {
	lastID          string
	lastUsername    string
	lastDisplayName string
	lastType        string
}

func (s *inMemoryIdentityStore) UpsertIdentity(_ context.Context, id, username, displayName, typ string) (*domain.Identity, error) {
	s.lastID = id
	s.lastUsername = username
	s.lastDisplayName = displayName
	s.lastType = typ
	return &domain.Identity{ID: id, Username: username, DisplayName: displayName, Type: typ}, nil
}

func (*inMemoryIdentityStore) GetIdentityByID(_ context.Context, _ string) (*domain.Identity, error) {
	panic("not implemented in test stub")
}

func (*inMemoryIdentityStore) GetIdentityByUsername(_ context.Context, _ string) (*domain.Identity, error) {
	panic("not implemented in test stub")
}

func (*inMemoryIdentityStore) GetIdentityByPublicKey(_ context.Context, _ ssh.PublicKey) (*domain.Identity, error) {
	panic("not implemented in test stub")
}

func (*inMemoryIdentityStore) ListIdentities(_ context.Context) ([]*domain.Identity, error) {
	panic("not implemented in test stub")
}

func (*inMemoryIdentityStore) SetIdentityAdmin(_ context.Context, _ string, _ bool) error {
	panic("not implemented in test stub")
}

func (*inMemoryIdentityStore) AddIdentityPublicKey(_ context.Context, _ string, _ ssh.PublicKey) error {
	panic("not implemented in test stub")
}

func (*inMemoryIdentityStore) RemoveIdentityPublicKey(_ context.Context, _ string, _ int64) error {
	panic("not implemented in test stub")
}

func (*inMemoryIdentityStore) ListIdentityPublicKeys(_ context.Context, _ string) ([]*domain.PublicKey, error) {
	panic("not implemented in test stub")
}

func TestOIDCAuth_RejectsMissingOrWrongScheme(t *testing.T) {
	v := &stubValidator{id: auth.Identity{Subject: "sub-1"}}
	oa := NewOIDCAuth(v, &inMemoryIdentityStore{})

	handler := oa.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("downstream handler must not be called")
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
}

func TestOIDCAuth_RejectsInvalidToken(t *testing.T) {
	v := &stubValidator{err: errors.New("invalid jwt")}
	oa := NewOIDCAuth(v, &inMemoryIdentityStore{})

	handler := oa.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("downstream handler must not be called")
	}))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	req.Header.Set("Authorization", "Bearer bad-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if v.calls != 1 {
		t.Fatalf("validator calls = %d, want 1", v.calls)
	}
}

func TestOIDCAuth_ValidTokenProvisionsAndAttachesContext(t *testing.T) {
	v := &stubValidator{
		id: auth.Identity{
			Subject:    "oidc-sub-1",
			Username:   "alice",
			Name:       "Alice",
			Groups:     []string{"admin", "dev"},
			AuthMethod: "oidc",
		},
	}
	store := &inMemoryIdentityStore{}
	oa := NewOIDCAuth(v, store)

	var gotDomainID *domain.Identity
	var gotAuthID auth.Identity
	var gotAuthOK bool

	handler := oa.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotDomainID = domain.IdentityFromContext(r.Context())
		gotAuthID, gotAuthOK = auth.IdentityFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/repos", nil)
	req.Header.Set("Authorization", "Bearer valid-jwt")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if store.lastID != "oidc-sub-1" || store.lastUsername != "alice" || store.lastDisplayName != "Alice" || store.lastType != domain.IdentityTypeUser {
		t.Fatalf("unexpected upsert args: id=%q username=%q name=%q type=%q", store.lastID, store.lastUsername, store.lastDisplayName, store.lastType)
	}
	if gotDomainID == nil || gotDomainID.Username != "alice" {
		t.Fatalf("unexpected domain identity in context: %+v", gotDomainID)
	}
	if !gotAuthOK || !slices.Equal(gotAuthID.Groups, []string{"admin", "dev"}) || gotAuthID.AuthMethod != "oidc" {
		t.Fatalf("unexpected auth identity in context: %+v (ok=%v)", gotAuthID, gotAuthOK)
	}
}
