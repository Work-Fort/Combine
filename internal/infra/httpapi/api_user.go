package web

import (
	"fmt"
	"net/http"

	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

type currentUserResponse struct {
	Subject    string   `json:"subject"`
	Username   string   `json:"username"`
	Type       string   `json:"type,omitempty"`
	AuthMethod string   `json:"auth_method"`
	Scopes     []string `json:"scopes,omitempty"`
	SuperAdmin bool     `json:"super_admin"`
	// PolicyAdmin says whether the caller may manage the policy and settings.
	PolicyAdmin bool `json:"policy_admin"`
	// Teams lists the Hive teams that count for this credential.
	Teams []string `json:"teams"`
	// SuperAdminNote explains why a principal named as a super admin is not
	// one with the credential used for this request.
	SuperAdminNote string `json:"super_admin_note,omitempty"`
}

// RegisterUserRoutes registers the route describing the caller. Every
// authenticated caller may use it.
func RegisterUserRoutes(r *mux.Router) {
	r.HandleFunc("/user", handleCurrentUser).Methods("GET")
}

func handleCurrentUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := auth.IdentityFromContext(ctx)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var snap policy.Snapshot
	if p := policy.ProviderFromContext(ctx); p != nil {
		snap = p.Snapshot(ctx)
	}
	pol, caller := snap.Policy, policy.CallerOf(id)
	resp := currentUserResponse{
		Subject:     id.Subject,
		Username:    id.CanonicalName(),
		Type:        id.Type,
		AuthMethod:  id.AuthMethod,
		Scopes:      id.Scopes,
		SuperAdmin:  pol.IsSuperAdmin(caller),
		PolicyAdmin: pol != nil && pol.Allows(caller, policy.CapPolicyAdmin, "", ""),
		Teams:       snap.Teams.Of(caller.Principal),
	}
	switch {
	case resp.SuperAdmin:
	case !pol.ListedSuperAdmin(caller) && pol.NamesSuperAdmin(caller):
		resp.SuperAdminNote = fmt.Sprintf("listed as a super admin by username, which grants nothing; only OIDC subjects count, and yours is %q", id.Subject)
	case pol.ListedSuperAdmin(caller):
		resp.SuperAdminNote = "listed as a super admin, but this credential does not prove a person is calling; sign in through OIDC"
	}
	writeJSON(w, http.StatusOK, resp)
}
