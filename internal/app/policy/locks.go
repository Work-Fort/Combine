package policy

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

// LockRefusal returns why the caller may not make or remove a lock for ref of
// repo, or "" if they may. Access to the repository must have been checked: that
// check asks about any branch, and no hook sees the ref of a lock.
func LockRefusal(ctx context.Context, repo, ref string) string {
	pol := ActiveFromContext(ctx)
	if pol == nil {
		return ""
	}
	if authID, ok := domain.CallerFromContext(ctx); ok && pol.AllowsRef(CallerOf(authID), repo, ref) {
		return ""
	}
	if ref == "" {
		return "a lock without a ref needs repo:write that is not limited to branches"
	}
	return fmt.Sprintf("your repo:write access does not cover locks for %q", ref)
}
