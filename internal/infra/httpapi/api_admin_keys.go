package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/types/known/timestamppb"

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

// keyManager is an authorized caller of the key API.
type keyManager struct {
	*policyRequest
	// delegated is set for callers with agent-key:manage but not policy:admin.
	// They only reach the keys of agents, and create none with rights over the
	// policy or over keys.
	delegated bool
}

func authorizeKeyManager(w http.ResponseWriter, r *http.Request) (keyManager, bool) {
	req, ok := authorizeGlobal(w, r, policy.CapPolicyAdmin, policy.CapAgentKeyManage)
	if !ok {
		return keyManager{}, false
	}
	return keyManager{policyRequest: req, delegated: !req.holds(policy.CapPolicyAdmin)}, true
}

// sees reports whether the caller may know about the keys of owner.
func (m keyManager) sees(owner *domain.Identity) bool {
	return !m.delegated || owner.Type == domain.IdentityTypeAgent
}

func apiKeyToProto(k *domain.APIKey, owner *domain.Identity) *combinev1.CombineApiKey {
	return &combinev1.CombineApiKey{
		Id:        strconv.FormatInt(k.ID, 10),
		Name:      k.Name,
		Principal: owner.Username,
		KeyPrefix: k.KeyPrefix,
		Scopes:    k.Scopes,
		ExpiresAt: plainTimePtr(k.ExpiresAt),
		CreatedAt: timestamppb.New(k.CreatedAt),
		RevokedAt: plainTimePtr(k.RevokedAt),
	}
}

// createdAPIKeyToProto is apiKeyToProto with the plaintext key, which is
// returned here only.
func createdAPIKeyToProto(k *domain.APIKey, owner *domain.Identity, plaintext string) *combinev1.CreateCombineApiKeyResponse {
	a := apiKeyToProto(k, owner)
	return &combinev1.CreateCombineApiKeyResponse{
		Id:        a.Id,
		Name:      a.Name,
		Principal: a.Principal,
		KeyPrefix: a.KeyPrefix,
		Scopes:    a.Scopes,
		ExpiresAt: a.ExpiresAt,
		CreatedAt: a.CreatedAt,
		RevokedAt: a.RevokedAt,
		Key:       plaintext,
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
// with bootstrap or super admin rights. Delegated callers also get it for agents
// with rights over the policy or over keys.
func (m keyManager) agentForKey(ctx context.Context, store domain.Store, principal string) (*domain.Identity, error) {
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

	who := policy.Caller{Subject: principal, Username: principal, NameVouched: true}
	if ident != nil {
		who.Subject = ident.ID
	}
	if pol := m.snap.Policy; pol.IsBootstrap(who) || pol.NamesSuperAdmin(who) {
		return nil, fmt.Errorf("%w: %q is a super admin or bootstrap principal", errKeyPrincipal, principal)
	} else if m.delegated && pol.NamesPrivileged(who) {
		return nil, fmt.Errorf("%w: the policy gives %q \"*\", policy:*, agent-key:manage, bundle:act-for-user or bundle:upload-for-owner; creating its keys requires policy:admin", errKeyPrincipal, principal)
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
	caller, ok := authorizeKeyManager(w, r)
	if !ok {
		return
	}
	var req combinev1.CreateCombineApiKeyRequest
	// Strict: a misspelled expires_at must not create a key that never expires.
	if err := decodePlainBody(w, r, maxAPIKeyBody, &req, true); err != nil {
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
	if caller.delegated && slices.ContainsFunc(scopes, policy.IsGlobalCapability) {
		writeAPIKeyError(w, http.StatusForbidden, "policy:*, agent-key:manage, bundle:act-for-user and bundle:upload-for-owner scopes require policy:admin")
		return
	}
	var expiresAt *time.Time
	if req.ExpiresAt != nil {
		t := req.ExpiresAt.AsTime()
		expiresAt = &t
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		writeAPIKeyError(w, http.StatusBadRequest, "expires_at must be in the future")
		return
	}

	plaintext, prefix, hashHex, err := auth.GenerateAPIKey()
	if err != nil {
		apiKeyFailure(w, r, "failed to generate API key", err)
		return
	}
	ctx := r.Context()
	var owner *domain.Identity
	var key *domain.APIKey
	err = domain.StoreFromContext(ctx).Transaction(ctx, func(tx domain.Store) error {
		var err error
		if owner, err = caller.agentForKey(ctx, tx, req.Principal); err != nil {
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
			ExpiresAt:  expiresAt,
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
	logAPIKey(r, "API key created", caller.id, owner.Username, key.ID)
	writePlain(w, r, http.StatusCreated, createdAPIKeyToProto(key, owner, plaintext))
}

func handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	caller, ok := authorizeKeyManager(w, r)
	if !ok {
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
	if errors.Is(err, domain.ErrIdentityNotFound) || err == nil && !caller.sees(owner) {
		writePlainList(w, r, http.StatusOK, []*combinev1.CombineApiKey{})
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
	writePlainList(w, r, http.StatusOK, protoList(keys, func(k *domain.APIKey) *combinev1.CombineApiKey { return apiKeyToProto(k, owner) }))
}

func handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	caller, ok := authorizeKeyManager(w, r)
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
		if caller.sees(owner) {
			err = store.RevokeAPIKey(ctx, owner.ID, keyID)
		} else {
			err = domain.ErrAPIKeyNotFound
		}
	}
	switch {
	case errors.Is(err, domain.ErrAPIKeyNotFound):
		writeAPIKeyError(w, http.StatusNotFound, "API key not found")
	case err != nil:
		apiKeyFailure(w, r, "failed to revoke API key", err)
	default:
		logAPIKey(r, "API key revoked", caller.id, owner.Username, keyID)
		w.WriteHeader(http.StatusNoContent)
	}
}
