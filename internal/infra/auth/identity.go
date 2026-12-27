// Package auth provides generic OpenID Connect (OIDC) JWT verification
// and the TLS configuration of the mTLS listener for Combine.
package auth

import "errors"

// ErrInvalidToken indicates a malformed or unverified token.
var ErrInvalidToken = errors.New("invalid token")
