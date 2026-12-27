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

type contextKey int

const identityContextKey contextKey = iota

// NameTrust says which policy principals a caller's username may match.
type NameTrust = domain.NameTrust

// The values of NameTrust.
const (
	NameClaimed = domain.NameClaimed
	NameVouched = domain.NameVouched
	NameForeign = domain.NameForeign
)

// Identity represents an authenticated human, agent, or service caller.
type Identity = domain.Caller

// AuthMethodOIDC marks identities established by an OIDC token.
const AuthMethodOIDC = domain.AuthMethodOIDC

// IdentityContextKey returns the context key used for auth.Identity.
func IdentityContextKey() any {
	return identityContextKey
}

// ContextWithIdentity returns a copy of ctx with id attached.
func ContextWithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityContextKey, id)
}

// IdentityFromContext retrieves the authenticated Identity from ctx, if present.
func IdentityFromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityContextKey).(Identity)
	return id, ok
}

// Validator validates a bearer credential and returns its Identity.
type Validator interface {
	Validate(ctx context.Context, token string) (Identity, error)
}
