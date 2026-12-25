package web

import (
	"context"
	"net/http"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func authorize(ctx context.Context, capability, repo, branch string) bool {
	return authorizeBy(ctx, capability, func(pol *policy.Policy, c policy.Caller) bool {
		return pol.Allows(c, capability, repo, branch)
	})
}

// authorizeRef reports whether the caller may write to ref of repo, as
// policy.Policy.AllowsRef decides it.
func authorizeRef(ctx context.Context, repo, ref string) bool {
	return authorizeBy(ctx, "repo:write", func(pol *policy.Policy, c policy.Caller) bool {
		return pol.AllowsRef(c, repo, ref)
	})
}

// authorizeBy checks the scopes of the credential for capability, and asks
// allows if there is a policy.
func authorizeBy(ctx context.Context, capability string, allows func(*policy.Policy, policy.Caller) bool) bool {
	authID, hasAuth := auth.IdentityFromContext(ctx)
	if hasAuth && !policy.ScopeAllows(authID.Scopes, capability) {
		return false
	}

	pol := policy.ActiveFromContext(ctx)
	if pol == nil {
		return true
	}
	if !hasAuth {
		return false
	}
	return allows(pol, policy.CallerOf(authID))
}

func checkPolicy(w http.ResponseWriter, r *http.Request, capability, repo, branch string) bool {
	if !authorize(r.Context(), capability, repo, branch) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	return true
}

func policyAccessLevel(ctx context.Context, repo string) domain.AccessLevel {
	switch {
	case authorize(ctx, "repo:admin", repo, ""):
		return domain.AdminAccess
	case authorize(ctx, "repo:write", repo, ""):
		return domain.ReadWriteAccess
	case authorize(ctx, "repo:read", repo, ""):
		return domain.ReadOnlyAccess
	default:
		return domain.NoAccess
	}
}
