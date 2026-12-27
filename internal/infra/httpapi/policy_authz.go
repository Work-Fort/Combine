package web

import (
	"context"
	"net/http"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

// policyRepoName returns the name to check rights on for a repository name of a
// request: the one the backend acts on. It returns false if cleaning the name
// again changes it, because then the backend could act on another repository.
func policyRepoName(repo string) (string, bool) {
	clean := utils.SanitizeRepo(repo)
	if clean == "" {
		// No repository has such a name, and an empty one means no repository.
		return repo, true
	}
	return clean, utils.SanitizeRepo(clean) == clean
}

func authorize(ctx context.Context, capability, repo, branch string) bool {
	allowed, err := decide(ctx, capability, repo, branch)
	return allowed && err == nil
}

// decide is authorize, but it returns domain.ErrProjectLeadsUnavailable if the
// answer depends on who is a Lead and nobody can say now.
func decide(ctx context.Context, capability, repo, branch string) (allowed bool, err error) {
	repo, ok := policyRepoName(repo)
	allowed = ok && authorizeBy(ctx, capability, func(pol *policy.Policy, c policy.Caller) bool {
		var may bool
		may, err = pol.Decide(c, capability, repo, branch)
		return may
	})
	return allowed, err
}

// authorizeRef reports whether the caller may write to ref of repo, as
// policy.Policy.AllowsRef decides it.
func authorizeRef(ctx context.Context, repo, ref string) bool {
	repo, ok := policyRepoName(repo)
	return ok && authorizeBy(ctx, "repo:write", func(pol *policy.Policy, c policy.Caller) bool {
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
	allowed, err := decide(r.Context(), capability, repo, branch)
	if err != nil {
		writeLeadsUnavailable(w, err)
		return false
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	return true
}

// writeLeadsUnavailable answers a request that depends on who is a Lead while Hive
// can't be asked.
func writeLeadsUnavailable(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error(), "code": "unavailable"})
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
