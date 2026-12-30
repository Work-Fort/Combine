package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// setupGrantsContract names the opt-in to setup grants for newly created teams in
	// the service manifest, and setupGrantsBasePath is where it is served.
	setupGrantsContract = "workfort.common.v1.delegation_opt_in"
	setupGrantsBasePath = "/api/v1" + setupGrantsRoute
	setupGrantsRoute    = "/policy/setup-grants"
)

// RegisterSetupGrantRoutes registers the routes of
// workfort/common/v1/delegation_opt_in.proto. All of them, reading included, are for
// the policy administrator only, never for a delegated one.
func RegisterSetupGrantRoutes(r *mux.Router) {
	r.HandleFunc(setupGrantsRoute+"/rules", handleListSetupGrantRules).Methods("GET")
	r.HandleFunc(setupGrantsRoute+"/rules/enable", setupGrantChange((*delegation.SetupGrants).Enable)).Methods("POST")
	r.HandleFunc(setupGrantsRoute+"/rules/disable", setupGrantChange((*delegation.SetupGrants).Disable)).Methods("POST")
	r.HandleFunc(setupGrantsRoute+"/grants", handleListSetupGrants).Methods("GET")
	r.HandleFunc(setupGrantsRoute+"/grants/revoke", setupGrantChange((*delegation.SetupGrants).Revoke)).Methods("POST")
	r.HandleFunc(setupGrantsRoute+"/grants/bulk-revoke", setupGrantChange((*delegation.SetupGrants).BulkRevoke)).Methods("POST")
}

// setupGrantChange serves a method whose request is the body.
func setupGrantChange[T any, Req interface {
	*T
	proto.Message
}, Resp proto.Message](change func(*delegation.SetupGrants, context.Context, domain.Caller, Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		admin, ok := authorizePolicy(w, r, policyAdmins)
		if !ok {
			return
		}
		req := Req(new(T))
		if !readSharedPolicyBody(w, r, req) {
			return
		}
		resp, err := change(delegation.SetupGrantsFromContext(r.Context()), r.Context(), admin.id, req)
		writeSetupGrants(w, r, resp, err)
	}
}

func handleListSetupGrantRules(w http.ResponseWriter, r *http.Request) {
	admin, ok := authorizePolicy(w, r, policyAdmins)
	if !ok {
		return
	}
	resp, err := delegation.SetupGrantsFromContext(r.Context()).ListRules(r.Context(), admin.id)
	writeSetupGrants(w, r, resp, err)
}

func handleListSetupGrants(w http.ResponseWriter, r *http.Request) {
	admin, ok := authorizePolicy(w, r, policyAdmins)
	if !ok {
		return
	}
	q := r.URL.Query()
	req := &commonv1.ListSetupGrantsRequest{
		ServicePrincipal: q.Get("service_principal"), Operation: q.Get("operation"), TeamId: q.Get("team_id"), PageToken: q.Get("page_token"),
	}
	if raw := q.Get("include_revoked"); raw != "" {
		revoked, err := strconv.ParseBool(raw)
		if err != nil {
			writePolicyError(w, http.StatusBadRequest, "invalid include_revoked")
			return
		}
		req.IncludeRevoked = revoked
	}
	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			writePolicyError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		req.Limit = uint32(limit)
	}
	resp, err := delegation.SetupGrantsFromContext(r.Context()).ListGrants(r.Context(), admin.id, req)
	writeSetupGrants(w, r, resp, err)
}

// writeSetupGrants answers with resp, or with err as the contract says.
func writeSetupGrants(w http.ResponseWriter, r *http.Request, resp proto.Message, err error) {
	var refused *delegation.Error
	switch {
	case err == nil:
		writeProto(w, r, http.StatusOK, resp)
	case errors.As(err, &refused):
		writeDelegationError(w, r, refused)
	case errors.Is(err, delegation.ErrNotPolicyAdmin):
		writePolicyError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, delegation.ErrSetupGrantRequest):
		writePolicyError(w, http.StatusBadRequest, strings.ReplaceAll(err.Error(), "\n", "; "))
	case errors.Is(err, domain.ErrNotFound):
		writePolicyError(w, http.StatusNotFound, "no such setup grant was issued")
	default:
		log.FromContext(r.Context()).Error("cannot read or change setup grants", "err", err)
		writePolicyError(w, http.StatusInternalServerError, "internal error")
	}
}
