package web

import (
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

// The answer of api_user.go before it had a Proto type.
type currentUserResponse struct {
	Subject        string   `json:"subject"`
	Username       string   `json:"username"`
	Type           string   `json:"type,omitempty"`
	AuthMethod     string   `json:"auth_method"`
	Scopes         []string `json:"scopes,omitempty"`
	SuperAdmin     bool     `json:"super_admin"`
	PolicyAdmin    bool     `json:"policy_admin"`
	Teams          []string `json:"teams"`
	SuperAdminNote string   `json:"super_admin_note,omitempty"`
}

func TestCurrentUserStaysPlain(t *testing.T) {
	samePlainFor(t, same, func(u currentUserResponse) *combinev1.CurrentUser {
		return &combinev1.CurrentUser{
			Subject: u.Subject, Username: u.Username, Type: u.Type, AuthMethod: u.AuthMethod, Scopes: u.Scopes, SuperAdmin: u.SuperAdmin,
			PolicyAdmin: u.PolicyAdmin, Teams: u.Teams, SuperAdminNote: u.SuperAdminNote,
		}
	}, currentUserResponse{Teams: []string{}})
}
