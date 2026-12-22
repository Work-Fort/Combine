package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

type createTokenRequest struct {
	Name          string   `json:"name"`
	Scopes        []string `json:"scopes,omitempty"`
	ExpiresInDays *int     `json:"expires_in_days,omitempty"`
}

type tokenResponse struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	Scopes     []string   `json:"scopes"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

type createTokenResponse struct {
	tokenResponse
	Token string `json:"token"`
}

// RegisterTokenRoutes registers scoped cbk_ API token management routes.
func RegisterTokenRoutes(r *mux.Router) {
	r.HandleFunc("/user/tokens", handleListTokens).Methods("GET")
	r.HandleFunc("/user/tokens", handleCreateToken).Methods("POST")
	r.HandleFunc("/user/tokens/{id}", handleRevokeToken).Methods("DELETE")
}

func tokenToResponse(k *domain.APIKey) tokenResponse {
	scopes := k.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return tokenResponse{
		ID:         k.ID,
		Name:       k.Name,
		KeyPrefix:  k.KeyPrefix,
		Scopes:     scopes,
		ExpiresAt:  k.ExpiresAt,
		LastUsedAt: k.LastUsedAt,
		RevokedAt:  k.RevokedAt,
		CreatedAt:  k.CreatedAt,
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

	resp := make([]tokenResponse, 0, len(keys))
	for _, k := range keys {
		resp = append(resp, tokenToResponse(k))
	}
	writeJSON(w, http.StatusOK, resp)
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

	var req createTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this credential's scopes don't include policy:*, agent-key:manage, arcade:act-for-player or bundle:upload-for-owner, so the new token needs explicit scopes without them"})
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

	writeJSON(w, http.StatusCreated, createTokenResponse{
		tokenResponse: tokenToResponse(created),
		Token:         plaintext,
	})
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
