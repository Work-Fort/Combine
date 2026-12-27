package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/principal"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/domain/lfs"
)

// lfsTokenLifetime is how long an SSH caller may use LFS over HTTP.
const lfsTokenLifetime = 5 * time.Minute

// NewLFSToken lets the caller in ctx, who came over SSH, use LFS of the repository
// in ctx over HTTP. The caller of NewLFSToken must have checked access; each
// request with the token is checked again.
func (d *Backend) NewLFSToken(ctx context.Context) (lfs.AuthenticateResponse, error) {
	logger := log.FromContext(ctx).WithPrefix("ssh.lfs-authenticate")
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		logger.Error("missing identity")
		return lfs.AuthenticateResponse{}, domain.ErrUserNotFound
	}
	repo := domain.RepoFromContext(ctx)
	if repo == nil {
		logger.Error("missing repository")
		return lfs.AuthenticateResponse{}, domain.ErrRepoNotFound
	}

	now := time.Now()
	expiresAt := now.Add(lfsTokenLifetime)
	caller, _ := domain.CallerFromContext(ctx)
	token, err := d.cfg.Ports.LFSTokens.Sign(domain.LFSClaims{
		Subject:     fmt.Sprintf("%s#%s", identity.Username, identity.ID),
		Repo:        repo.Name,
		IssuedAt:    now,
		Expires:     expiresAt,
		Principal:   caller.Principal,
		NameVouched: caller.NameTrust == domain.NameVouched,
	})
	if err != nil {
		logger.Error("failed to sign token", "err", err)
		return lfs.AuthenticateResponse{}, err
	}

	href := fmt.Sprintf("%s/%s.git/info/lfs", domain.ServerSettingsFromContext(ctx).HTTP.PublicURL, repo.Name)
	logger.Debug("generated token", "href", href, "expires_at", expiresAt)
	return lfs.AuthenticateResponse{
		Header:    map[string]string{"Authorization": "Bearer " + token},
		Href:      href,
		ExpiresAt: expiresAt,
		ExpiresIn: lfsTokenLifetime,
	}, nil
}

// ErrNotLFSToken means that a bearer token is not a valid LFS token for the
// repository. It may be a token of another kind.
var ErrNotLFSToken = errors.New("not an LFS token")

// LFSTokenCaller returns who may use an LFS token for the repository in ctx. The
// error is ErrNotLFSToken, or another one if a valid token must be refused.
func (d *Backend) LFSTokenCaller(ctx context.Context, token string) (*domain.Identity, domain.Caller, error) {
	logger := log.FromContext(ctx).WithPrefix("http.auth")
	repo := domain.RepoFromContext(ctx)
	if repo == nil || d.cfg.Ports.LFSTokens == nil {
		return nil, domain.Caller{}, ErrNotLFSToken
	}
	claims, err := d.cfg.Ports.LFSTokens.Check(token, repo.Name)
	if err != nil {
		logger.Debug("failed to parse lfs jwt", "err", err)
		return nil, domain.Caller{}, ErrNotLFSToken
	}

	username, id, ok := strings.Cut(claims.Subject, "#")
	if !ok {
		logger.Error("invalid jwt subject", "subject", claims.Subject)
		return nil, domain.Caller{}, errors.New("invalid subject")
	}
	identity, err := d.IdentityByUsername(ctx, username)
	if err != nil {
		logger.Error("failed to get identity", "err", err)
		return nil, domain.Caller{}, err
	}
	if identity.ID != id {
		logger.Error("invalid jwt subject: identity ID mismatch", "subject", claims.Subject)
		return nil, domain.Caller{}, errors.New("identity ID mismatch")
	}
	trust, err := principal.Trust(ctx, d.store, identity)
	if err != nil {
		logger.Error("failed to check username", "err", err)
		return nil, domain.Caller{}, err
	}
	if claims.NameVouched {
		trust = domain.NameVouched
	}
	return identity, domain.Caller{
		Subject:    identity.ID,
		Username:   identity.Username,
		Name:       identity.DisplayName,
		AuthMethod: "lfs-jwt",
		Principal:  claims.Principal,
		NameTrust:  trust,
	}, nil
}

// LFSFiles returns the LFS files of a repository.
func (d *Backend) LFSFiles(repoID int64) domain.LFSStorage { return d.cfg.Ports.LFS.Repo(repoID) }
