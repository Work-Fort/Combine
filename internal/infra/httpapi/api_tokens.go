package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// RegisterTokenRoutes registers scoped cbk_ API token management routes.
func RegisterTokenRoutes(r *mux.Router) {
	r.HandleFunc("/user/tokens", handleListTokens).Methods("GET")
	r.HandleFunc("/user/tokens", handleCreateToken).Methods("POST")
	r.HandleFunc("/user/tokens/{id}", handleRevokeToken).Methods("DELETE")
}

func tokenToProto(k *domain.APIKey) *combinev1.UserToken {
	return &combinev1.UserToken{
		Id:         k.ID,
		Name:       k.Name,
		KeyPrefix:  k.KeyPrefix,
		Scopes:     k.Scopes,
		ExpiresAt:  plainTimePtr(k.ExpiresAt),
		LastUsedAt: plainTimePtr(k.LastUsedAt),
		RevokedAt:  plainTimePtr(k.RevokedAt),
		CreatedAt:  timestamppb.New(k.CreatedAt),
	}
}

// createdTokenToProto is tokenToProto with the token itself, which is returned
// here only.
func createdTokenToProto(k *domain.APIKey, token string) *combinev1.CreateUserTokenResponse {
	t := tokenToProto(k)
	return &combinev1.CreateUserTokenResponse{
		Id:         t.Id,
		Name:       t.Name,
		KeyPrefix:  t.KeyPrefix,
		Scopes:     t.Scopes,
		ExpiresAt:  t.ExpiresAt,
		LastUsedAt: t.LastUsedAt,
		RevokedAt:  t.RevokedAt,
		CreatedAt:  t.CreatedAt,
		Token:      token,
	}
}

func handleListTokens(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if !checkPolicy(w, r, "key:manage", "", "") {
		return
	}

	store := domain.StoreFromContext(ctx)
	keys, err := store.ListAPIKeysByIdentity(ctx, identity.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list tokens"})
		return
	}

	writePlainList(w, r, http.StatusOK, protoList(keys, tokenToProto))
}

func handleCreateToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if !checkPolicy(w, r, "key:manage", "", "") {
		return
	}

	var req combinev1.CreateUserTokenRequest
	if err := decodePlainBody(w, r, maxWireBody, &req, false); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}

	authID, _ := auth.IdentityFromContext(ctx)
	if policy.ScopesExceed(authID.Scopes, req.Scopes) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this credential's scopes don't include policy:*, agent-key:manage, bundle:act-for-user or bundle:upload-for-owner, so the new token needs explicit scopes without them"})
		return
	}

	var expiresAt *time.Time
	if req.ExpiresInDays != nil {
		if *req.ExpiresInDays <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expires_in_days must be positive"})
			return
		}
		exp := time.Now().UTC().Add(time.Duration(*req.ExpiresInDays) * 24 * time.Hour)
		expiresAt = &exp
	}

	plaintext, prefix, hashHex, err := auth.GenerateAPIKey()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to generate token"})
		return
	}

	store := domain.StoreFromContext(ctx)
	created, err := store.CreateAPIKey(ctx, &domain.APIKey{
		IdentityID: identity.ID,
		Name:       req.Name,
		KeyPrefix:  prefix,
		KeyHash:    hashHex,
		Scopes:     req.Scopes,
		ExpiresAt:  expiresAt,
		Principal:  authID.Principal,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create token"})
		return
	}

	writePlain(w, r, http.StatusCreated, createdTokenToProto(created, plaintext))
}

func handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if !checkPolicy(w, r, "key:manage", "", "") {
		return
	}

	keyID, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid token ID"})
		return
	}

	store := domain.StoreFromContext(ctx)
	if err := store.RevokeAPIKey(ctx, identity.ID, keyID); err != nil {
		if errors.Is(err, domain.ErrAPIKeyNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "token not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to revoke token"})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
