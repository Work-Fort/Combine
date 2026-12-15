package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"charm.land/log/v2"
	"github.com/golang-jwt/jwt/v5"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/jwk"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
)

// LFSClaims are the claims of the short-lived tokens issued for Git LFS.
type LFSClaims struct {
	jwt.RegisteredClaims
	// Principal is the team principal of the credential used over SSH.
	Principal domain.Principal `json:"combine_principal"`
	// NameVouched is set if that credential vouched for the username.
	NameVouched bool `json:"combine_name_vouched,omitempty"`
}

// LFSAuthenticate implements the Git LFS SSH authentication command.
func LFSAuthenticate(ctx context.Context, cmd ServiceCommand) error {
	if len(cmd.Args) < 2 {
		return errors.New("missing args")
	}

	logger := log.FromContext(ctx).WithPrefix("ssh.lfs-authenticate")
	operation := cmd.Args[1]
	if operation != lfs.OperationDownload && operation != lfs.OperationUpload {
		logger.Errorf("invalid operation: %s", operation)
		return errors.New("invalid operation")
	}

	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		logger.Errorf("missing identity")
		return domain.ErrUserNotFound
	}

	repo := domain.RepoFromContext(ctx)
	if repo == nil {
		logger.Errorf("missing repository")
		return domain.ErrRepoNotFound
	}

	cfg := config.FromContext(ctx)
	kp, err := jwk.NewPair(cfg)
	if err != nil {
		logger.Error("failed to get JWK pair", "err", err)
		return err
	}

	now := time.Now()
	expiresIn := time.Minute * 5
	expiresAt := now.Add(expiresIn)
	authID, _ := auth.IdentityFromContext(ctx)
	claims := LFSClaims{Principal: authID.Principal, NameVouched: authID.NameTrust == auth.NameVouched, RegisteredClaims: jwt.RegisteredClaims{
		Subject:   fmt.Sprintf("%s#%s", identity.Username, identity.ID),
		ExpiresAt: jwt.NewNumericDate(expiresAt),
		NotBefore: jwt.NewNumericDate(now),
		IssuedAt:  jwt.NewNumericDate(now),
		Issuer:    cfg.HTTP.PublicURL,
		Audience: []string{
			repo.Name,
		},
	}}

	token := jwt.NewWithClaims(jwk.SigningMethod, claims)
	token.Header["kid"] = kp.JWK().KeyID
	j, err := token.SignedString(kp.PrivateKey())
	if err != nil {
		logger.Error("failed to sign token", "err", err)
		return err
	}

	href := fmt.Sprintf("%s/%s.git/info/lfs", cfg.HTTP.PublicURL, repo.Name)
	logger.Debug("generated token", "token", j, "href", href, "expires_at", expiresAt)

	return json.NewEncoder(cmd.Stdout).Encode(lfs.AuthenticateResponse{
		Header: map[string]string{
			"Authorization": fmt.Sprintf("Bearer %s", j),
		},
		Href:      href,
		ExpiresAt: expiresAt,
		ExpiresIn: expiresIn,
	})
}
