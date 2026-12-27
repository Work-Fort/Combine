package web

import (
	"errors"
	"net/http"
	"strings"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/domain"
)

// authenticate authenticates the identity from the Git HTTP request.
func authenticate(r *http.Request) (*domain.Identity, domain.Caller, error) {
	identity, authID, err := parseAuthHdr(r)
	if err != nil || identity == nil {
		if errors.Is(err, ErrInvalidToken) || errors.Is(err, principal.ErrNameTaken) {
			return nil, domain.Caller{}, err
		}
		return nil, domain.Caller{}, domain.ErrUserNotFound
	}

	return identity, authID, nil
}

// ErrInvalidHeader is returned when the authorization header is invalid.
var ErrInvalidHeader = errors.New("invalid authorization header")

func parseAuthHdr(r *http.Request) (*domain.Identity, domain.Caller, error) {
	ctx := r.Context()
	httpAuth := httpAuthFromContext(ctx)

	if httpAuth != nil && httpAuth.opts.MTLSOnly {
		ident, authID, err := httpAuth.AuthenticateRequest(r)
		if errors.Is(err, principal.ErrNameTaken) {
			return nil, domain.Caller{}, err
		}
		if err != nil {
			return nil, domain.Caller{}, ErrInvalidToken
		}
		return ident, authID, nil
	}

	header := r.Header.Get("Authorization")
	if header == "" {
		return nil, domain.Caller{}, ErrInvalidHeader
	}

	logger := log.FromContext(ctx).WithPrefix("http.auth")
	be := backend.FromContext(ctx)

	logger.Debug("authorization auth header", "method", r.Method, "path", r.URL.Path)

	scheme, cred, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok {
		return nil, domain.Caller{}, ErrInvalidHeader
	}
	cred = strings.TrimSpace(cred)

	switch strings.ToLower(scheme) {
	case "basic":
		if _, password, basicOK := r.BasicAuth(); basicOK && domain.IsAPIKey(password) && httpAuth != nil {
			ident, authID, err := httpAuth.AuthenticateAPIKey(ctx, password)
			if err != nil {
				return nil, domain.Caller{}, ErrInvalidToken
			}
			return ident, authID, nil
		}
		return nil, domain.Caller{}, ErrInvalidHeader

	case "bearer":
		if domain.IsAPIKey(cred) && httpAuth != nil {
			ident, authID, err := httpAuth.AuthenticateAPIKey(ctx, cred)
			if err != nil {
				return nil, domain.Caller{}, ErrInvalidToken
			}
			return ident, authID, nil
		}

		// Try Combine's internal Ed25519 LFS JWT first when a repo is in context.
		ident, authID, err := be.LFSTokenCaller(ctx, cred)
		if err == nil {
			return ident, authID, nil
		}
		if !errors.Is(err, backend.ErrNotLFSToken) {
			return nil, domain.Caller{}, ErrInvalidToken
		}

		// Fall back to OIDC JWT if configured.
		if httpAuth != nil && httpAuth.opts.OIDCValidator != nil {
			ident, authID, err := httpAuth.AuthenticateBearer(ctx, cred)
			if err == nil {
				return ident, authID, nil
			}
			if errors.Is(err, principal.ErrNameTaken) {
				return nil, domain.Caller{}, err
			}
		}
		return nil, domain.Caller{}, ErrInvalidToken

	default:
		return nil, domain.Caller{}, ErrInvalidHeader
	}
}

// ErrInvalidToken is returned when a token is invalid.
var ErrInvalidToken = errors.New("invalid token")
