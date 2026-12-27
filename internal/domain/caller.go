package domain

import "context"

// NameTrust says which policy principals a caller's username may match. The zero
// value is the safe choice for a name that its holder may have picked.
type NameTrust string

const (
	// NameClaimed usernames match principals that name them exactly, but no
	// wildcards.
	NameClaimed NameTrust = ""
	// NameVouched usernames were assigned to the caller, for example by a
	// certificate. They match wildcards too.
	NameVouched NameTrust = "vouched"
	// NameForeign usernames are the ID of another identity and match nothing.
	NameForeign NameTrust = "foreign"
)

// Caller is the person, agent or service that makes a request, as its verified
// credential says. It is made where the request comes in.
type Caller struct {
	Subject string `json:"subject"`
	// Username is empty if an OIDC token does not name one.
	Username   string   `json:"username,omitempty"`
	Name       string   `json:"name,omitempty"`
	Groups     []string `json:"groups,omitempty"`
	Scopes     []string `json:"scopes,omitempty"`
	AuthMethod string   `json:"auth_method"` // "oidc", "mtls", "apikey", "ssh", "lfs-jwt"
	// Type is the caller's IdentityType* as established by the
	// credential itself, or empty when the credential does not say.
	Type string `json:"type,omitempty"`
	// Principal is the team principal the credential proves, if any: the
	// certificate name of an mTLS agent, the subject of a person signed in
	// through OIDC, or whichever of those created the API key or SSH key.
	// Never derive it from a username or a stored identity.
	Principal Principal `json:"-"`
	// NameTrust qualifies Username. The subject is always trusted.
	NameTrust NameTrust `json:"-"`
}

// AuthMethodOIDC marks identities established by an OIDC token.
const AuthMethodOIDC = "oidc"

// IsHuman reports whether the credential proves that a person is calling. Only
// an OIDC sign-in does: client certificates belong to agents and services, and
// API keys, SSH credentials and the LFS tokens derived from them do not say who
// holds them. It must never be derived from a name or a stored identity.
func (c Caller) IsHuman() bool {
	return c.AuthMethod == AuthMethodOIDC && c.Type == IdentityTypeUser
}

// CanonicalName returns the preferred canonical identifier for the caller
// (Username when set, falling back to Subject).
func (c Caller) CanonicalName() string {
	if c.Username != "" {
		return c.Username
	}
	return c.Subject
}

var callerContextKey = &contextKey{"caller"}

// CallerContextKey returns the context key used for a Caller. SSH sessions set it
// directly.
func CallerContextKey() any { return callerContextKey }

// WithCaller returns a copy of ctx with the caller of the request.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerContextKey, c)
}

// CallerFromContext returns the caller of the request, if it has a verified
// credential.
func CallerFromContext(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerContextKey).(Caller)
	return c, ok
}
