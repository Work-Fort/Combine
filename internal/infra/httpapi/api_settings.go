package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const (
	maxSettingBody = 4 << 10
	// maxSettingChanges bounds the listing to the most recent changes.
	maxSettingChanges = 500
)

// RegisterSettingRoutes registers the server settings API.
func RegisterSettingRoutes(r *mux.Router) {
	r.HandleFunc("/settings", handleListSettings).Methods("GET")
	r.HandleFunc("/settings/changes", handleListSettingChanges).Methods("GET")
	r.HandleFunc("/settings/{key}", handleGetSetting).Methods("GET")
	r.HandleFunc("/settings/{key}", handlePutSetting).Methods("PUT")
}

type settingResponse struct {
	Key         string               `json:"key"`
	Value       string               `json:"value"`
	Source      domain.SettingSource `json:"source"`
	Default     string               `json:"default"`
	Description string               `json:"description"`
	// Error is set if the value in the database is unusable.
	Error string `json:"error,omitempty"`
}

type settingChangeResponse struct {
	ID         string    `json:"id"`
	Key        string    `json:"key"`
	OldValue   string    `json:"old_value"`
	NewValue   string    `json:"new_value"`
	ActorID    string    `json:"actor_id"`
	ActorName  string    `json:"actor_name"`
	AuthMethod string    `json:"auth_method"`
	CreatedAt  time.Time `json:"created_at"`
}

func toSettingResponse(s settings.Setting) settingResponse {
	resp := settingResponse{Key: s.Key, Value: s.Value, Source: s.Source, Default: s.Default, Description: s.Description}
	if s.Invalid != nil {
		resp.Error = "invalid value in the database: " + s.Invalid.Error()
	}
	return resp
}

// authorizePolicyAdmin requires policy:admin. Like the policy API, it denies
// when no policy is active.
func authorizePolicyAdmin(w http.ResponseWriter, r *http.Request) (auth.Identity, bool) {
	req, ok := authorizeGlobal(w, r, policy.CapPolicyAdmin)
	if !ok {
		return auth.Identity{}, false
	}
	return req.id, true
}

// authorizeGlobal requires one of caps. It denies when no policy is active.
func authorizeGlobal(w http.ResponseWriter, r *http.Request, caps ...string) (*policyRequest, bool) {
	ctx := r.Context()
	id, ok := auth.IdentityFromContext(ctx)
	if provider := policy.ProviderFromContext(ctx); ok && provider != nil {
		provider.Invalidate()
		req := &policyRequest{provider: provider, snap: provider.Snapshot(ctx), id: id}
		if req.snap.Policy != nil && slices.ContainsFunc(caps, req.holds) {
			return req, true
		}
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	return nil, false
}

func writeSettingError(w http.ResponseWriter, r *http.Request, err error) {
	status, msg := http.StatusInternalServerError, "failed to access settings"
	switch {
	case errors.Is(err, domain.ErrInvalidSetting):
		status, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, domain.ErrNotFound):
		status, msg = http.StatusNotFound, "setting not found"
	default:
		log.FromContext(r.Context()).Error("failed to access settings", "err", err)
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func handleListSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicyAdmin(w, r); !ok {
		return
	}
	list, err := backend.FromContext(r.Context()).Settings().List(r.Context())
	if err != nil {
		writeSettingError(w, r, err)
		return
	}
	resp := make([]settingResponse, 0, len(list))
	for _, s := range list {
		resp = append(resp, toSettingResponse(s))
	}
	writeJSON(w, http.StatusOK, resp)
}

func writeSetting(w http.ResponseWriter, r *http.Request, key string) {
	s, err := backend.FromContext(r.Context()).Settings().Get(r.Context(), key)
	if err != nil {
		writeSettingError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toSettingResponse(s))
}

func handleGetSetting(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicyAdmin(w, r); ok {
		writeSetting(w, r, mux.Vars(r)["key"])
	}
}

func handlePutSetting(w http.ResponseWriter, r *http.Request) {
	id, ok := authorizePolicyAdmin(w, r)
	if !ok {
		return
	}
	var body struct {
		Value *string `json:"value"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSettingBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Value == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "value is required and must be a string"})
		return
	}
	key := mux.Vars(r)["key"]
	actor := domain.SettingActor{ID: id.Subject, Name: id.CanonicalName(), AuthMethod: id.AuthMethod}
	if err := backend.FromContext(r.Context()).Settings().Set(r.Context(), actor, map[string]string{key: *body.Value}); err != nil {
		writeSettingError(w, r, err)
		return
	}
	writeSetting(w, r, key)
}

func handleListSettingChanges(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizePolicyAdmin(w, r); !ok {
		return
	}
	changes, err := backend.FromContext(r.Context()).Settings().Changes(r.Context(), maxSettingChanges)
	if err != nil {
		writeSettingError(w, r, err)
		return
	}
	resp := make([]settingChangeResponse, 0, len(changes))
	for _, c := range changes {
		resp = append(resp, settingChangeResponse{
			ID: c.ID, Key: c.Key, OldValue: c.OldValue, NewValue: c.NewValue,
			ActorID: c.Actor.ID, ActorName: c.Actor.Name, AuthMethod: c.Actor.AuthMethod, CreatedAt: c.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, resp)
}
