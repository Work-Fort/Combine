package domain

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

// Caller is an authenticated human, agent, or service caller.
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
func (id Caller) IsHuman() bool {
	return id.AuthMethod == AuthMethodOIDC && id.Type == IdentityTypeUser
}

// CanonicalName returns the preferred canonical identifier for the caller
// (Username when set, falling back to Subject).
func (id Caller) CanonicalName() string {
	if id.Username != "" {
		return id.Username
	}
	return id.Subject
}
