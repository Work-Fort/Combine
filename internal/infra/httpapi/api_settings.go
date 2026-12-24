package web

import (
	"errors"
	"io"
	"net/http"
	"slices"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/encoding/protojson"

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

// The codes of a refused settings call, as listed in
// workfort/combine/v1/settings.proto.
const (
	settingCodeInvalidRequest = "invalid_request"
	settingCodeInvalid        = "invalid_setting"
	settingCodeForbidden      = "forbidden"
	settingCodeNotFound       = "setting_not_found"
	settingCodeInternal       = "internal"
)

func settingToProto(s settings.Setting) *combinev1.Setting {
	out := &combinev1.Setting{
		Key: s.Key, Value: &s.Value, Source: string(s.Source), Default: &s.Default, Description: s.Description,
		ValueType: s.Type, AllowedValues: s.AllowedValues,
	}
	if s.Invalid != nil {
		out.Error = "invalid value in the database: " + s.Invalid.Error()
	}
	return out
}

func settingChangeToProto(c *domain.SettingChange) *combinev1.SettingChange {
	return &combinev1.SettingChange{
		Id: c.ID, Key: c.Key, OldValue: c.OldValue, NewValue: c.NewValue,
		ActorId: c.Actor.ID, ActorName: c.Actor.Name, AuthMethod: c.Actor.AuthMethod, CreatedAt: protoTime(c.CreatedAt),
	}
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
	req, ok := globalRequest(r, caps...)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	}
	return req, ok
}

// globalRequest is authorizeGlobal without an answer for refused callers.
func globalRequest(r *http.Request, caps ...string) (*policyRequest, bool) {
	ctx := r.Context()
	id, ok := auth.IdentityFromContext(ctx)
	if provider := policy.ProviderFromContext(ctx); ok && provider != nil {
		provider.Invalidate()
		req := &policyRequest{provider: provider, snap: provider.Snapshot(ctx), id: id}
		if req.snap.Policy != nil && slices.ContainsFunc(caps, req.holds) {
			return req, true
		}
	}
	return nil, false
}

// authorizeSettings is authorizePolicyAdmin with the settings API's error body.
func authorizeSettings(w http.ResponseWriter, r *http.Request) (auth.Identity, bool) {
	req, ok := globalRequest(r, policy.CapPolicyAdmin)
	if !ok {
		refuseSetting(w, r, http.StatusForbidden, settingCodeForbidden, "forbidden")
		return auth.Identity{}, false
	}
	return req.id, true
}

func refuseSetting(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	writeProto(w, r, status, &combinev1.ApiError{Error: msg, Code: code})
}

func writeSettingError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidSetting):
		refuseSetting(w, r, http.StatusBadRequest, settingCodeInvalid, err.Error())
	case errors.Is(err, domain.ErrNotFound):
		refuseSetting(w, r, http.StatusNotFound, settingCodeNotFound, "setting not found")
	default:
		log.FromContext(r.Context()).Error("failed to access settings", "err", err)
		refuseSetting(w, r, http.StatusInternalServerError, settingCodeInternal, "failed to access settings")
	}
}

func handleListSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizeSettings(w, r); !ok {
		return
	}
	list, err := backend.FromContext(r.Context()).Settings().List(r.Context())
	if err != nil {
		writeSettingError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, &combinev1.ListSettingsResponse{Settings: protoList(list, settingToProto)})
}

func writeSetting(w http.ResponseWriter, r *http.Request, key string) {
	s, err := backend.FromContext(r.Context()).Settings().Get(r.Context(), key)
	if err != nil {
		writeSettingError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, settingToProto(s))
}

func handleGetSetting(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizeSettings(w, r); ok {
		writeSetting(w, r, mux.Vars(r)["key"])
	}
}

func handlePutSetting(w http.ResponseWriter, r *http.Request) {
	id, ok := authorizeSettings(w, r)
	if !ok {
		return
	}
	var req combinev1.UpdateSettingRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSettingBody))
	if err == nil {
		// Unlike wire.Unmarshal, this refuses unknown fields: a misspelled one
		// must not pass for a change.
		err = protojson.Unmarshal(body, &req)
	}
	// {} and a null value both decode as a missing value. An empty one is a
	// real value, which clears the setting.
	if err != nil || req.Value == nil {
		refuseSetting(w, r, http.StatusBadRequest, settingCodeInvalidRequest, "value is required and must be a string")
		return
	}
	key := mux.Vars(r)["key"]
	actor := domain.SettingActor{ID: id.Subject, Name: id.CanonicalName(), AuthMethod: id.AuthMethod}
	if err := backend.FromContext(r.Context()).Settings().Set(r.Context(), actor, map[string]string{key: req.GetValue()}); err != nil {
		writeSettingError(w, r, err)
		return
	}
	writeSetting(w, r, key)
}

func handleListSettingChanges(w http.ResponseWriter, r *http.Request) {
	if _, ok := authorizeSettings(w, r); !ok {
		return
	}
	changes, err := backend.FromContext(r.Context()).Settings().Changes(r.Context(), maxSettingChanges)
	if err != nil {
		writeSettingError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, &combinev1.ListSettingChangesResponse{Changes: protoList(changes, settingChangeToProto)})
}
