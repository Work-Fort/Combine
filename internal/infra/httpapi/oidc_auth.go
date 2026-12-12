package web

import (
	"net/http"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
)

// OIDCAuth wraps an auth.Validator (such as OIDCProvider) and auto-provisions
// identities in Combine's store on each authenticated request.
type OIDCAuth struct {
	validator auth.Validator
	store     domain.IdentityStore
}

// NewOIDCAuth creates an OIDCAuth backed by validator and store.
func NewOIDCAuth(validator auth.Validator, store domain.IdentityStore) *OIDCAuth {
	return &OIDCAuth{validator: validator, store: store}
}

// Close releases any background resources held by the underlying validator.
func (o *OIDCAuth) Close() {
	if o == nil || o.validator == nil {
		return
	}
	if closer, ok := o.validator.(interface{ Close() }); ok {
		closer.Close()
	}
}

// Middleware returns an http.Handler middleware that validates OIDC Bearer JWTs,
// auto-provisions the identity in Combine's store, and attaches both
// auth.Identity and domain.Identity to the request context.
func (o *OIDCAuth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		scheme, token, ok := strings.Cut(authHeader, " ")
		token = strings.TrimSpace(token)
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}

		authID, err := o.validator.Validate(r.Context(), token)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}

		identity, err := o.store.UpsertIdentity(
			r.Context(),
			authID.Subject,
			authID.CanonicalName(),
			authID.Name,
			domain.IdentityTypeUser,
		)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}

		ctx := auth.ContextWithIdentity(r.Context(), authID)
		ctx = domain.WithIdentityContext(ctx, identity)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
