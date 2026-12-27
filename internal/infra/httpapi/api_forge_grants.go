package web

import (
	"io"
	"net/http"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/grants"
)

// RegisterForgeGrantRoutes registers the routes with which a person gives Combine
// access to one repository on a forge (combine/v1/import_source.proto). Only a
// person who is signed in themselves can call them.
func RegisterForgeGrantRoutes(r *mux.Router) {
	r.HandleFunc("/forge-grants", handleCreateForgeGrant).Methods("POST")
	r.HandleFunc("/forge-grants", handleListForgeGrants).Methods("GET")
	r.HandleFunc("/forge-grants/{grant_id}/revoke", handleRevokeForgeGrant).Methods("POST")
}

// readGrantBody decodes the body into m. The answer to a bad one never has any of it,
// because there can be a token in it.
func readGrantBody(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProvisioningBody))
	if err == nil {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "The body is not a valid request for this call.")
		return false
	}
	return true
}

func handleCreateForgeGrant(w http.ResponseWriter, r *http.Request) {
	var req combinev1.CreateForgeGrantRequest
	if !readGrantBody(w, r, &req) {
		return
	}
	resp, refused := grants.FromContext(r.Context()).Create(r.Context(), delegatingCaller(r), &req)
	writeProvisioned(w, r, http.StatusCreated, resp, refused)
}

func handleListForgeGrants(w http.ResponseWriter, r *http.Request) {
	resp, refused := grants.FromContext(r.Context()).List(r.Context(), delegatingCaller(r), r.URL.Query().Get("page_token"))
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleRevokeForgeGrant(w http.ResponseWriter, r *http.Request) {
	var req combinev1.RevokeForgeGrantRequest
	if !readGrantBody(w, r, &req) {
		return
	}
	resp, refused := grants.FromContext(r.Context()).Revoke(r.Context(), delegatingCaller(r), mux.Vars(r)["grant_id"], &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}
