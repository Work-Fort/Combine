package jwk

import (
	"errors"

	"github.com/charmbracelet/keygen"
	"github.com/golang-jwt/jwt/v5"

	"github.com/Work-Fort/Combine/internal/domain"
)

// LFSTokens is the domain.LFSTokens that signs with the SSH host key.
type LFSTokens struct {
	Key func() (*keygen.SSHKeyPair, error)
	// Issuer is the public URL of the server.
	Issuer string
}

var _ domain.LFSTokens = LFSTokens{}

type lfsClaims struct {
	jwt.RegisteredClaims
	Principal   domain.Principal `json:"combine_principal"`
	NameVouched bool             `json:"combine_name_vouched,omitempty"`
}

// Sign implements domain.LFSTokens.
func (t LFSTokens) Sign(c domain.LFSClaims) (string, error) {
	kp, err := NewPair(t.Key)
	if err != nil {
		return "", err
	}
	token := jwt.NewWithClaims(SigningMethod, lfsClaims{
		Principal: c.Principal, NameVouched: c.NameVouched,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   c.Subject,
			ExpiresAt: jwt.NewNumericDate(c.Expires),
			NotBefore: jwt.NewNumericDate(c.IssuedAt),
			IssuedAt:  jwt.NewNumericDate(c.IssuedAt),
			Issuer:    t.Issuer,
			Audience:  []string{c.Repo},
		},
	})
	token.Header["kid"] = kp.JWK().KeyID
	return token.SignedString(kp.PrivateKey())
}

// Check implements domain.LFSTokens.
func (t LFSTokens) Check(bearer, repo string) (domain.LFSClaims, error) {
	kp, err := t.Key()
	if err != nil {
		return domain.LFSClaims{}, err
	}
	var c lfsClaims
	token, err := jwt.ParseWithClaims(bearer, &c, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodEd25519); !ok {
			return nil, errors.New("invalid signing method")
		}
		return kp.CryptoPublicKey(), nil
	},
		jwt.WithIssuer(t.Issuer),
		jwt.WithIssuedAt(),
		jwt.WithAudience(repo),
	)
	if err != nil {
		return domain.LFSClaims{}, err
	}
	if !token.Valid {
		return domain.LFSClaims{}, errors.New("invalid token")
	}
	claims := domain.LFSClaims{Subject: c.Subject, Repo: repo, Principal: c.Principal, NameVouched: c.NameVouched}
	if c.IssuedAt != nil {
		claims.IssuedAt = c.IssuedAt.Time
	}
	if c.ExpiresAt != nil {
		claims.Expires = c.ExpiresAt.Time
	}
	return claims, nil
}
