package domain

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// CredentialChange is a tracked change: something that must not come back when
// the database is restored. The mark holds it before the database changes.
type CredentialChange struct {
	ID   string               `json:"id"`
	Kind CredentialChangeKind `json:"kind"`
	// Credential is what loses something. Empty for a recovery.
	Credential string `json:"credential,omitempty"`
	// Actions and Repositories are taken away by a narrowing.
	Actions      []string `json:"actions,omitempty"`
	Repositories []string `json:"repositories,omitempty"`
	// Operation claims the credential.
	Operation string `json:"operation,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Generation is the new one of a recovery.
	Generation int64 `json:"generation,omitempty"`
}

// CredentialChangeKind is what a tracked change does.
type CredentialChangeKind string

// Kinds of tracked changes.
const (
	CredentialChangeEnd      CredentialChangeKind = "end"
	CredentialChangeNarrow   CredentialChangeKind = "narrow"
	CredentialChangeClaim    CredentialChangeKind = "claim"
	CredentialChangeRecovery CredentialChangeKind = "recovery"
)

// CredentialMarkState is the content of the freshness mark.
type CredentialMarkState struct {
	Generation int64             `json:"generation"`
	Current    string            `json:"current"`
	Pending    *CredentialChange `json:"pending,omitempty"`
}

// CredentialMark is the small record outside everything that a restore brings
// back. Only its holder may call it. Errors never name a file or host, because
// the health report shows them to everybody.
type CredentialMark interface {
	// ID stays the same for the same mark, also after a restart.
	ID() string
	// Read returns ErrNoCredentialMark if none was made yet, and
	// ErrCredentialMarkDamaged if it makes no sense.
	Read() (CredentialMarkState, error)
	// Write replaces the content. It is durable when Write returns.
	Write(CredentialMarkState) error
	// Close gives the mark up.
	Close() error
}

// Mark errors.
var (
	ErrNoCredentialMark      = errors.New("there is no freshness mark")
	ErrCredentialMarkHeld    = errors.New("another process holds the freshness mark")
	ErrCredentialMarkDamaged = errors.New("the freshness mark is damaged")
)

// CredentialKeyFile keeps the keys that encrypt the credentials, outside the
// database. Errors never name a file.
type CredentialKeyFile interface {
	// ReadKeys returns fs.ErrNotExist if there are none.
	ReadKeys() ([]byte, error)
	// CreateKeys stores the first content, for its owner only. It never replaces
	// anything, and is durable when it returns.
	CreateKeys(content []byte) error
}

// CredentialFiles is what the credentials need outside the database: the keys
// and the freshness mark.
type CredentialFiles interface {
	CredentialKeyFile
	// Configured reports whether there is a place for both.
	Configured() bool
	// InDataDir reports whether one of them is in the data directory, where a
	// restore would bring it back.
	InDataDir() bool
	// OpenMark takes the mark for this process. It returns ErrCredentialMarkHeld
	// if another one has it.
	OpenMark() (CredentialMark, error)
}

// ForgeGitCall is one git command that talks to a forge.
type ForgeGitCall struct {
	// Dir is the repository.
	Dir string
	// Repo is the name of a repository that Combine hosts, instead of Dir.
	Repo string
	// Args gives the arguments for the URL of the repository on the forge.
	Args func(url string) []string
	// Network adds proxy and certificate settings to the environment, as
	// network.Snapshot.GitEnv does. It may be nil.
	Network func(env []string, rawURL string) ([]string, error)
}

// ForgeGit runs git for a repository on a forge.
type ForgeGit interface {
	// RunWithToken runs one command for exactly this OWNER/REPO at origin. The
	// token is in no argument, environment, file or URL, goes to no other place,
	// and is redacted from the output and the error. Nothing of the command runs
	// any more when it returns.
	RunWithToken(ctx context.Context, origin, repository string, token ForgeToken, call ForgeGitCall) (string, error)
	// RunPublic is the same without any credential, for a public repository. It fails
	// if the forge asks for one.
	RunPublic(ctx context.Context, origin, repository string, call ForgeGitCall) (string, error)
}

const redactedToken = "[redacted]"

// ForgeToken is a decrypted token with the user name that goes with it. It
// prints as [redacted] everywhere; only Reveal gives the value.
type ForgeToken struct{ user, value string }

// NewForgeToken returns the token value of user.
func NewForgeToken(user, value string) ForgeToken { return ForgeToken{user: user, value: value} }

// User returns the user name to send with the token.
func (t ForgeToken) User() string { return t.user }

// Reveal returns the token, to send it to the forge.
func (t ForgeToken) Reveal() string { return t.value }

// Format implements fmt.Formatter for every verb.
func (ForgeToken) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redactedToken)) }

func (ForgeToken) String() string { return redactedToken }

// MarshalText implements encoding.TextMarshaler, for JSON too.
func (ForgeToken) MarshalText() ([]byte, error) { return []byte(redactedToken), nil }

// Redact replaces the token in text, also as it looks in a URL or header.
func (t ForgeToken) Redact(text string) string {
	if t.value == "" {
		return text
	}
	return strings.NewReplacer(
		base64.StdEncoding.EncodeToString([]byte(t.user+":"+t.value)), redactedToken,
		t.value, redactedToken,
		url.QueryEscape(t.value), redactedToken,
		url.PathEscape(t.value), redactedToken,
	).Replace(text)
}

// ValidForgeRepository reports whether r is an exact OWNER/REPO name.
func ValidForgeRepository(r string) bool {
	owner, name, ok := strings.Cut(r, "/")
	for _, part := range []string{owner, name} {
		if part == "" || part == "." || part == ".." || strings.Trim(part, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") != "" {
			return false
		}
	}
	return ok
}
