package web

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/domain"
)

type httpAuthContextKey struct{}

// WithHTTPAuthContext attaches httpAuth to ctx so downstream handlers (such as Git HTTP)
// can reuse the listener's authentication configuration.
func WithHTTPAuthContext(ctx context.Context, h *HTTPAuth) context.Context {
	return context.WithValue(ctx, httpAuthContextKey{}, h)
}

func httpAuthFromContext(ctx context.Context) *HTTPAuth {
	if h, ok := ctx.Value(httpAuthContextKey{}).(*HTTPAuth); ok {
		return h
	}
	return nil
}

// HTTPAuthOptions configures HTTP and mTLS authentication for a listener.
type HTTPAuthOptions struct {
	OIDCValidator domain.TokenValidator
	Store         domain.Store
	MTLSOnly      bool
	MTLSSANSuffix string
}

// HTTPAuth validates OIDC Bearer JWTs, cbk_ scoped API keys, or TLS 1.3 mTLS
// client certificates and provisions/resolves local domain identities.
type HTTPAuth struct {
	opts HTTPAuthOptions
}

// NewHTTPAuth creates an HTTPAuth configured with opts.
func NewHTTPAuth(opts HTTPAuthOptions) *HTTPAuth {
	return &HTTPAuth{opts: opts}
}

// Close releases any background resources held by the OIDC validator.
func (h *HTTPAuth) Close() {
	if h == nil || h.opts.OIDCValidator == nil {
		return
	}
	if closer, ok := h.opts.OIDCValidator.(interface{ Close() }); ok {
		closer.Close()
	}
}

var errUnauthorized = errors.New("unauthorized")

// certificateCaller returns the caller that the client certificate of a TLS
// connection proves.
func certificateCaller(state *tls.ConnectionState, sanSuffix string) (domain.Caller, error) {
	if state == nil || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return domain.Caller{}, errors.New("client certificate required")
	}
	return domain.CertificateCaller(state.VerifiedChains[0][0], sanSuffix)
}

var errInternalAuth = errors.New("internal auth error")

// AuthenticateAPIKey validates a plaintext cbk_ API key against the store.
func (h *HTTPAuth) AuthenticateAPIKey(ctx context.Context, plaintext string) (*domain.Identity, domain.Caller, error) {
	if h == nil || h.opts.Store == nil || !domain.IsAPIKey(plaintext) {
		return nil, domain.Caller{}, ErrInvalidToken
	}

	sum := domain.HashAPIKey(plaintext)
	key, ident, err := h.opts.Store.GetAPIKeyByHash(ctx, sum)
	if err != nil {
		if errors.Is(err, domain.ErrAPIKeyNotFound) {
			return nil, domain.Caller{}, ErrInvalidToken
		}
		return nil, domain.Caller{}, errInternalAuth
	}
	if key.RevokedAt != nil {
		return nil, domain.Caller{}, ErrInvalidToken
	}
	if key.ExpiresAt != nil && time.Now().After(*key.ExpiresAt) {
		return nil, domain.Caller{}, ErrInvalidToken
	}

	trust, err := principal.Trust(ctx, h.opts.Store, ident)
	if err != nil {
		return nil, domain.Caller{}, errInternalAuth
	}

	_ = h.opts.Store.TouchAPIKeyLastUsed(ctx, key.ID)

	authID := domain.Caller{
		Subject:    ident.ID,
		Username:   ident.Username,
		Name:       ident.DisplayName,
		Scopes:     key.Scopes,
		AuthMethod: "apikey",
		Type:       ident.Type,
		Principal:  key.Principal,
		NameTrust:  trust,
	}
	return ident, authID, nil
}

// AuthenticateBearer validates a Bearer token (cbk_ API key or OIDC JWT).
func (h *HTTPAuth) AuthenticateBearer(ctx context.Context, token string) (*domain.Identity, domain.Caller, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, domain.Caller{}, errUnauthorized
	}

	if domain.IsAPIKey(token) {
		return h.AuthenticateAPIKey(ctx, token)
	}

	if h == nil || h.opts.OIDCValidator == nil {
		return nil, domain.Caller{}, errUnauthorized
	}

	authID, err := h.opts.OIDCValidator.Validate(ctx, token)
	if err != nil {
		return nil, domain.Caller{}, ErrInvalidToken
	}

	if h.opts.Store == nil {
		return nil, domain.Caller{}, errInternalAuth
	}
	ident, authID, err := principal.SignIn(ctx, h.opts.Store, authID)
	if err != nil {
		return nil, domain.Caller{}, storeError(err)
	}
	return ident, authID, nil
}

// storeError hides the details of err, except from callers whose name is taken.
func storeError(err error) error {
	if errors.Is(err, principal.ErrNameTaken) {
		return err
	}
	return errInternalAuth
}

// AuthenticateRequest authenticates an HTTP request according to the listener mode.
func (h *HTTPAuth) AuthenticateRequest(r *http.Request) (*domain.Identity, domain.Caller, error) {
	if h == nil {
		return nil, domain.Caller{}, errUnauthorized
	}
	ctx := r.Context()

	if h.opts.MTLSOnly {
		authID, err := certificateCaller(r.TLS, h.opts.MTLSSANSuffix)
		if err != nil {
			return nil, domain.Caller{}, errUnauthorized
		}
		if h.opts.Store == nil {
			return nil, domain.Caller{}, errInternalAuth
		}
		ident, err := principal.Agent(ctx, h.opts.Store, authID.CanonicalName(), authID.Name)
		if err != nil {
			return nil, domain.Caller{}, storeError(err)
		}
		return ident, authID, nil
	}

	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	scheme, token, ok := strings.Cut(authHeader, " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return nil, domain.Caller{}, errUnauthorized
	}
	return h.AuthenticateBearer(ctx, token)
}

// Middleware returns an http.Handler middleware that authenticates requests and
// attaches both domain.Caller and domain.Identity to the request context.
func (h *HTTPAuth) Middleware(next http.Handler) http.Handler {
	return h.middleware(next, func(w http.ResponseWriter, _ *http.Request, status int, message string) {
		writeJSON(w, status, map[string]string{"error": message})
	})
}

// middleware is Middleware for routes that answer in their own way, with refuse, if the
// caller can't be signed in.
func (h *HTTPAuth) middleware(next http.Handler, refuse func(w http.ResponseWriter, r *http.Request, status int, message string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ident, authID, err := h.AuthenticateRequest(r)
		if err != nil {
			if errors.Is(err, errInternalAuth) {
				refuse(w, r, http.StatusInternalServerError, "internal error")
				return
			}
			if errors.Is(err, principal.ErrNameTaken) {
				refuse(w, r, http.StatusForbidden, err.Error())
				return
			}
			refuse(w, r, http.StatusUnauthorized, "unauthorized")
			return
		}

		ctx := domain.WithCaller(r.Context(), authID)
		ctx = domain.WithIdentityContext(ctx, ident)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
