// Package auth provides generic OpenID Connect (OIDC) JWT verification
// and identity helpers for Combine.
package auth

import (
	"context"
	"errors"

	"github.com/Work-Fort/Combine/internal/domain"
)

var (
	// ErrUnauthorized indicates missing or rejected credentials.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrInvalidToken indicates a malformed or unverified token.
	ErrInvalidToken = errors.New("invalid token")
)

// Validator validates a bearer credential and returns the caller it proves.
type Validator interface {
	Validate(ctx context.Context, token string) (domain.Caller, error)
}
