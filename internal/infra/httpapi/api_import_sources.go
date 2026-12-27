package web

import (
	"io"
	"net/http"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/domain"
)

const maxImportSourceBody = 16 << 10

// RegisterImportSourceRoutes registers the routes with which a person lets Combine
// read a repository once with their own token (combine/v1/import_source.proto). No
// service can call them for somebody.
func RegisterImportSourceRoutes(r *mux.Router) {
	r.HandleFunc("/import-sources", handleCreateImportSource).Methods("POST")
	r.HandleFunc("/import-sources/{import_ref}", handleDeleteImportSource).Methods("DELETE")
}

// directPerson returns the person who calls, signed in as themselves.
func directPerson(w http.ResponseWriter, r *http.Request) (domain.Caller, bool) {
	caller, ok := domain.CallerFromContext(r.Context())
	if !ok || !backend.FromContext(r.Context()).CallerIsPerson(r.Context()) {
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "Only a person can do this, signed in directly.")
		return domain.Caller{}, false
	}
	return caller, true
}

func handleCreateImportSource(w http.ResponseWriter, r *http.Request) {
	person, ok := directPerson(w, r)
	if !ok {
		return
	}
	var req combinev1.CreateImportSourceRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxImportSourceBody))
	if err == nil {
		err = wire.Unmarshal(body, &req)
	}
	if err != nil {
		// Never the error itself: the body has a token.
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "The body is not a valid request for this call.")
		return
	}
	resp, refused := provisioning.FromContext(r.Context()).CreateImportSource(r.Context(), person, &req)
	writeProvisioned(w, r, http.StatusCreated, resp, refused)
}

func handleDeleteImportSource(w http.ResponseWriter, r *http.Request) {
	person, ok := directPerson(w, r)
	if !ok {
		return
	}
	resp, refused := provisioning.FromContext(r.Context()).DeleteImportSource(r.Context(), person, mux.Vars(r)["import_ref"])
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}
