package web

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"charm.land/log/v2"
	"github.com/golang-jwt/jwt/v5"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	git "github.com/Work-Fort/Combine/internal/infra/gitutil"
	"github.com/Work-Fort/Combine/internal/infra/principal"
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
		if _, password, basicOK := r.BasicAuth(); basicOK && auth.IsAPIKey(password) && httpAuth != nil {
			ident, authID, err := httpAuth.AuthenticateAPIKey(ctx, password)
			if err != nil {
				return nil, domain.Caller{}, ErrInvalidToken
			}
			return ident, authID, nil
		}
		return nil, domain.Caller{}, ErrInvalidHeader

	case "bearer":
		if auth.IsAPIKey(cred) && httpAuth != nil {
			ident, authID, err := httpAuth.AuthenticateAPIKey(ctx, cred)
			if err != nil {
				return nil, domain.Caller{}, ErrInvalidToken
			}
			return ident, authID, nil
		}

		// Try Combine's internal Ed25519 LFS JWT first when a repo is in context.
		if claims, err := parseJWT(ctx, cred); err == nil {
			subParts := strings.SplitN(claims.Subject, "#", 2)
			if len(subParts) != 2 {
				logger.Error("invalid jwt subject", "subject", claims.Subject)
				return nil, domain.Caller{}, ErrInvalidToken
			}

			identity, err := be.IdentityByUsername(ctx, subParts[0])
			if err != nil {
				logger.Error("failed to get identity", "err", err)
				return nil, domain.Caller{}, ErrInvalidToken
			}

			if identity.ID != subParts[1] {
				logger.Error("invalid jwt subject: identity ID mismatch", "subject", claims.Subject)
				return nil, domain.Caller{}, ErrInvalidToken
			}

			trust, err := principal.Trust(ctx, domain.StoreFromContext(ctx), identity)
			if err != nil {
				logger.Error("failed to check username", "err", err)
				return nil, domain.Caller{}, ErrInvalidToken
			}
			if claims.NameVouched {
				trust = domain.NameVouched
			}

			authID := domain.Caller{
				Subject:    identity.ID,
				Username:   identity.Username,
				Name:       identity.DisplayName,
				AuthMethod: "lfs-jwt",
				Principal:  claims.Principal,
				NameTrust:  trust,
			}
			return identity, authID, nil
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

func parseJWT(ctx context.Context, bearer string) (*git.LFSClaims, error) {
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx).WithPrefix("http.auth")
	kp, err := config.KeyPair(cfg)
	if err != nil {
		return nil, err
	}

	repo := domain.RepoFromContext(ctx)
	if repo == nil {
		return nil, errors.New("missing repository")
	}

	token, err := jwt.ParseWithClaims(bearer, &git.LFSClaims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodEd25519); !ok {
			return nil, errors.New("invalid signing method")
		}

		return kp.CryptoPublicKey(), nil
	},
		jwt.WithIssuer(cfg.HTTP.PublicURL),
		jwt.WithIssuedAt(),
		jwt.WithAudience(repo.Name),
	)
	if err != nil {
		logger.Debug("failed to parse lfs jwt", "err", err)
		return nil, ErrInvalidToken
	}

	claims, ok := token.Claims.(*git.LFSClaims)
	if !token.Valid || !ok {
		return nil, ErrInvalidToken
	}

	return claims, nil
}
