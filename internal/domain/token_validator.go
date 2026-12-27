package domain

import "context"

// TokenValidator is the port that validates a bearer credential and returns the caller it proves.
type TokenValidator interface {
	Validate(ctx context.Context, token string) (Caller, error)
}
