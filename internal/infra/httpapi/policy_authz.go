package web

import (
	"context"
	"net/http"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func authorize(ctx context.Context, capability, repo, branch string) bool {
	authID, hasAuth := auth.IdentityFromContext(ctx)
	if hasAuth && !policy.ScopeAllows(authID.Scopes, capability) {
		return false
	}

	reloader := policy.ReloaderFromContext(ctx)
	if reloader == nil {
		return true
	}

	pol := reloader.Current()
	if pol == nil || !hasAuth {
		return false
	}
	return pol.CanWithScopes(
		authID.Subject,
		authID.Username,
		authID.Groups,
		authID.Scopes,
		capability,
		repo,
		branch,
	)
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
