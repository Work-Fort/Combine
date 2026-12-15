package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

const maxAPIKeyBody = 64 << 10

// errKeyPrincipal is returned for principals that may not get keys here.
var errKeyPrincipal = errors.New("principal not allowed")

// RegisterAPIKeyRoutes registers the admin API for the cbk_ keys of agents.
// WorkFort services share its contract, so IDs are strings, unlike those of
// /user/tokens.
func RegisterAPIKeyRoutes(r *mux.Router) {
	r.HandleFunc("/api-keys", handleListAPIKeys).Methods("GET")
	r.HandleFunc("/api-keys", handleCreateAPIKey).Methods("POST")
	r.HandleFunc("/api-keys/{id}", handleRevokeAPIKey).Methods("DELETE")
}

type apiKeyResponse struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Principal string     `json:"principal"`
	KeyPrefix string     `json:"key_prefix"`
	Scopes    []string   `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

type createAPIKeyResponse struct {
	apiKeyResponse
	// Key is the plaintext key. It is returned here only.
	Key string `json:"key"`
}

func toAPIKeyResponse(k *domain.APIKey, owner *domain.Identity) apiKeyResponse {
	return apiKeyResponse{
		ID:        strconv.FormatInt(k.ID, 10),
		Name:      k.Name,
		Principal: owner.Username,
		KeyPrefix: k.KeyPrefix,
		Scopes:    k.Scopes,
		ExpiresAt: k.ExpiresAt,
		CreatedAt: k.CreatedAt,
		RevokedAt: k.RevokedAt,
	}
}

func writeAPIKeyError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// apiKeyFailure reports an unexpected error without its details.
func apiKeyFailure(w http.ResponseWriter, r *http.Request, msg string, err error) {
	log.FromContext(r.Context()).Error(msg, "err", err)
	writeAPIKeyError(w, http.StatusInternalServerError, msg)
}

func logAPIKey(r *http.Request, msg string, by auth.Identity, principal string, keyID int64) {
	log.FromContext(r.Context()).Info(msg, "by", by.CanonicalName(), "by_id", by.Subject, "auth_method", by.AuthMethod,
		"principal", principal, "key_id", keyID)
}

// cleanKeyScopes drops blank scopes. It refuses an empty result, which would
// make an unrestricted key, and anything but a known capability.
func cleanKeyScopes(raw []string) ([]string, error) {
	var scopes []string
	for _, s := range raw {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if _, known := policy.KnownCapabilities[s]; !known {
			return nil, fmt.Errorf("unknown scope %q", s)
		}
		scopes = append(scopes, s)
	}
	if len(scopes) == 0 {
		return nil, errors.New("scopes are required")
	}
	return scopes, nil
}

// agentForKey returns the agent identity named principal, creating it if the
// name is new. It returns errKeyPrincipal for a person, a service, and anyone
// with bootstrap or super admin rights under pol.
func agentForKey(ctx context.Context, store domain.Store, pol *policy.Policy, principal string) (*domain.Identity, error) {
	ident, err := store.GetIdentityByUsername(ctx, principal)
	if errors.Is(err, domain.ErrIdentityNotFound) {
		// The name may be the ID of an identity with another username, which
		// the upsert below would take over.
		switch other, err := store.GetIdentityByID(ctx, principal); {
		case err == nil:
			return nil, fmt.Errorf("%w: %q is the ID of %q", errKeyPrincipal, principal, other.Username)
		case !errors.Is(err, domain.ErrIdentityNotFound):
			return nil, err
		}
		ident = nil
	} else if err != nil {
		return nil, err
	}

	who := policy.Caller{Subject: principal, Username: principal}
	if ident != nil {
		who.Subject = ident.ID
	}
	if pol.IsBootstrap(who) || pol.ListedSuperAdmin(who) {
		return nil, fmt.Errorf("%w: %q is a super admin or bootstrap principal", errKeyPrincipal, principal)
	}
	if ident == nil {
		return store.UpsertIdentity(ctx, principal, principal, principal, domain.IdentityTypeAgent)
	}
	if ident.Type != domain.IdentityTypeAgent {
		return nil, fmt.Errorf("%w: %q is not an agent", errKeyPrincipal, principal)
	}
	return ident, nil
}

func handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	admin, ok := authorizePolicyAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		Name      string     `json:"name"`
		Principal string     `json:"principal"`
		Scopes    []string   `json:"scopes"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAPIKeyBody))
	// A misspelled expires_at must not create a key that never expires.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeAPIKeyError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeAPIKeyError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := utils.ValidateUsername(req.Principal); err != nil {
		writeAPIKeyError(w, http.StatusBadRequest, "invalid principal: "+err.Error())
		return
	}
	scopes, err := cleanKeyScopes(req.Scopes)
	if err != nil {
		writeAPIKeyError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ExpiresAt != nil && !req.ExpiresAt.After(time.Now()) {
		writeAPIKeyError(w, http.StatusBadRequest, "expires_at must be in the future")
		return
	}

	plaintext, prefix, hashHex, err := auth.GenerateAPIKey()
	if err != nil {
		apiKeyFailure(w, r, "failed to generate API key", err)
		return
	}
	ctx := r.Context()
	pol := policy.ActiveFromContext(ctx)
	var owner *domain.Identity
	var key *domain.APIKey
	err = domain.StoreFromContext(ctx).Transaction(ctx, func(tx domain.Store) error {
		var err error
		if owner, err = agentForKey(ctx, tx, pol, req.Principal); err != nil {
			return err
		}
		// Principal stays empty: the key belongs to the agent, not to the admin
		// who made it, so it must not carry the admin's team grants.
		key, err = tx.CreateAPIKey(ctx, &domain.APIKey{
			IdentityID: owner.ID,
			Name:       req.Name,
			KeyPrefix:  prefix,
			KeyHash:    hashHex,
			Scopes:     scopes,
			ExpiresAt:  req.ExpiresAt,
		})
		return err
	})
	if errors.Is(err, errKeyPrincipal) {
		writeAPIKeyError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		apiKeyFailure(w, r, "failed to create API key", err)
		return
	}
	logAPIKey(r, "API key created", admin, owner.Username, key.ID)
	writeJSON(w, http.StatusCreated, createAPIKeyResponse{apiKeyResponse: toAPIKeyResponse(key, owner), Key: plaintext})
}

func handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicyAdmin(w, r); !ok {
		return
	}
	principal := r.URL.Query().Get("principal")
	if strings.TrimSpace(principal) == "" {
		writeAPIKeyError(w, http.StatusBadRequest, "principal is required")
		return
	}
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	owner, err := store.GetIdentityByUsername(ctx, principal)
	if errors.Is(err, domain.ErrIdentityNotFound) {
		writeJSON(w, http.StatusOK, []apiKeyResponse{})
		return
	}
	if err != nil {
		apiKeyFailure(w, r, "failed to resolve principal", err)
		return
	}
	keys, err := store.ListAPIKeysByIdentity(ctx, owner.ID)
	if err != nil {
		apiKeyFailure(w, r, "failed to list API keys", err)
		return
	}
	resp := make([]apiKeyResponse, 0, len(keys))
	for _, k := range keys {
		resp = append(resp, toAPIKeyResponse(k, owner))
	}
	writeJSON(w, http.StatusOK, resp)
}

func handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	admin, ok := authorizePolicyAdmin(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	var owner *domain.Identity
	keyID, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		err = domain.ErrAPIKeyNotFound
	} else if _, owner, err = store.GetAPIKey(ctx, keyID); err == nil {
		err = store.RevokeAPIKey(ctx, owner.ID, keyID)
	}
	switch {
	case errors.Is(err, domain.ErrAPIKeyNotFound):
		writeAPIKeyError(w, http.StatusNotFound, "API key not found")
	case err != nil:
		apiKeyFailure(w, r, "failed to revoke API key", err)
	default:
		logAPIKey(r, "API key revoked", admin, owner.Username, keyID)
		w.WriteHeader(http.StatusNoContent)
	}
}
