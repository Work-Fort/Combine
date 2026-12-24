package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/github"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const maxForgeBody = 1 << 20

// registerForgeRoutes registers the forge settings routes. They must come
// before the catch-all /repos/{repo} routes.
func registerForgeRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/forge/desired", handleGetForgeDesired).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/forge/desired", handleSetForgeDesired).Methods("PUT")
	r.HandleFunc("/repos/{repo:.+}/forge/diff", handleForgeDiff).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/forge/history", handleForgeHistory).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/forge", handleGetForge).Methods("GET")
}

// authorizeForgeAdmin requires repo:forge_admin. Without a policy, only
// Combine administrators hold it.
func authorizeForgeAdmin(ctx context.Context, repo string) bool {
	if policy.ActiveFromContext(ctx) != nil {
		return authorize(ctx, policy.CapRepoForgeAdmin, repo, "")
	}
	if authID, ok := auth.IdentityFromContext(ctx); ok && !policy.ScopeAllows(authID.Scopes, policy.CapRepoForgeAdmin) {
		return false
	}
	id := domain.IdentityFromContext(ctx)
	return id != nil && id.IsAdmin
}

func writeForgeError(w http.ResponseWriter, r *http.Request, err error) {
	var limited *github.RateLimitError
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, domain.ErrRepoNotFound):
		status = http.StatusNotFound
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository has no desired forge settings"})
		return
	case errors.Is(err, domain.ErrInvalidForgeSettings), errors.Is(err, backend.ErrUpstreamValidation):
		status = http.StatusBadRequest
	case errors.Is(err, domain.ErrSuperAdminRequired):
		status = http.StatusForbidden
	case errors.Is(err, domain.ErrForgeLockout):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, domain.ErrForgeRepoNotFound):
		status = http.StatusNotFound
	case errors.As(err, &limited):
		status = http.StatusServiceUnavailable
	case errors.Is(err, domain.ErrForgeAccessDenied), errors.Is(err, domain.ErrUnsupported):
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	default:
		log.FromContext(r.Context()).Error("forge request failed", "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "forge request failed"})
		return
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// writeForge answers with v, whose JSON has the fields of m. Going through JSON
// keeps the lists that are missing apart from the empty ones.
func writeForge(w http.ResponseWriter, r *http.Request, v any, m proto.Message) {
	if err := forgeToProto(v, m); err != nil {
		writeEncodeError(w, r, err)
		return
	}
	writePlain(w, r, http.StatusOK, m)
}

func forgeToProto(v any, m proto.Message) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return protojson.Unmarshal(data, m) // refuses fields that m doesn't have
}

func handleGetForge(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}
	state, err := backend.FromContext(r.Context()).ForgeLive(r.Context(), name)
	if err != nil {
		writeForgeError(w, r, err)
		return
	}
	writeForge(w, r, state, &combinev1.ForgeState{})
}

func handleGetForgeDesired(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}
	desired, err := backend.FromContext(r.Context()).ForgeDesired(r.Context(), name)
	if err != nil {
		writeForgeError(w, r, err)
		return
	}
	writeForge(w, r, desired, &combinev1.ForgeDesired{})
}

func handleSetForgeDesired(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := mux.Vars(r)["repo"]
	if !authorizeForgeAdmin(ctx, name) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: needs " + policy.CapRepoForgeAdmin})
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxForgeBody+1))
	if err != nil || len(data) > maxForgeBody {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body unreadable or larger than 1 MiB"})
		return
	}
	var req combinev1.SetForgeDesiredRequest
	members, err := unmarshalStrict(data, &req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body: " + err.Error()})
		return
	}
	if req.Settings == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "settings is required"})
		return
	}
	// The message holds branch rules as untyped values, whose keys nothing has
	// checked and whose numbers are doubles, so read them as they were sent.
	var settings domain.ForgeDesiredSettings
	dec := json.NewDecoder(bytes.NewReader(members["settings"]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&settings); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body: " + err.Error()})
		return
	}
	change := backend.ForgeDesiredChange{
		Settings:     settings,
		Note:         req.Note,
		Action:       r.Method + " " + r.URL.Path,
		AllowLockout: req.AllowLockout,
	}
	if id, ok := auth.IdentityFromContext(ctx); ok {
		change.CreatedBy, change.ActorID, change.AuthMethod = id.CanonicalName(), id.Subject, id.AuthMethod
		// Only people listed in super_admin, signed in as themselves, are
		// super admins; being human or an admin is not enough.
		change.SuperAdmin = policy.ActiveFromContext(ctx).IsSuperAdmin(policy.CallerOf(id))
	} else if id := domain.IdentityFromContext(ctx); id != nil {
		change.CreatedBy = id.Username
	}
	desired, err := backend.FromContext(ctx).SetForgeDesired(ctx, name, change)
	if err != nil {
		writeForgeError(w, r, err)
		return
	}
	writeForge(w, r, desired, &combinev1.ForgeDesired{})
}

func handleForgeDiff(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}
	diff, err := backend.FromContext(r.Context()).ForgeDiff(r.Context(), name)
	if err != nil {
		writeForgeError(w, r, err)
		return
	}
	writeForge(w, r, diff, &combinev1.ForgeDiff{})
}

func handleForgeHistory(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}
	revs, err := backend.FromContext(r.Context()).ForgeHistory(r.Context(), name)
	if err != nil {
		writeForgeError(w, r, err)
		return
	}
	writeForge(w, r, map[string]any{"revisions": revs}, &combinev1.ListForgeDesiredResponse{})
}
