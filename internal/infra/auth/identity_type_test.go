package auth

import (
	"errors"
	"maps"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestOIDCIdentityType(t *testing.T) {
	for name, c := range map[string]struct {
		claims map[string]any
		want   string
	}{
		"person":                    {map[string]any{"preferred_username": "alice", "azp": "combine"}, "user"},
		"explicit user":             {map[string]any{"type": "user"}, "user"},
		"explicit agent":            {map[string]any{"type": "agent"}, "agent"},
		"explicit service":          {map[string]any{"type": "service"}, "service"},
		"unrecognized type":         {map[string]any{"type": "robot"}, "service"},
		"malformed type":            {map[string]any{"type": 7}, "service"},
		"client credentials":        {map[string]any{"client_id": "sub"}, "service"},
		"client credentials by azp": {map[string]any{"azp": "sub"}, "service"},
		"client credentials by gty": {map[string]any{"gty": "client-credentials"}, "service"},
		"app token":                 {map[string]any{"idtyp": "app"}, "service"},
		"ID token":                  {map[string]any{"type": "id-token", "preferred_username": "alice", "aud": "combine"}, "user"},
		"ID token of a client":      {map[string]any{"type": "id-token", "azp": "sub"}, "service"},
		"almost an ID token":        {map[string]any{"type": "ID-Token"}, "service"},
		"list with an ID token":     {map[string]any{"type": []any{"id-token"}}, "service"},
		"service account":           {map[string]any{"clientHost": "192.0.2.1", "preferred_username": "alice"}, "service"},
	} {
		if got := oidcIdentityType("sub", c.claims); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestOIDCIdentityType_PrefixedClient(t *testing.T) {
	for name, c := range map[string]struct {
		subject string
		claims  map[string]any
		want    string
	}{
		"client claim":       {"client-x", map[string]any{"client_id": "x"}, "service"},
		"authorized party":   {"client-x", map[string]any{"azp": "x"}, "service"},
		"audience":           {"client-x", map[string]any{"aud": "x"}, "service"},
		"one of audiences":   {"client-x", map[string]any{"aud": []any{"combine", "x"}}, "service"},
		"as an ID token":     {"client-x", map[string]any{"aud": "x", "type": "id-token"}, "service"},
		"another client":     {"client-x", map[string]any{"client_id": "y", "aud": "combine"}, "user"},
		"no client":          {"client-", map[string]any{"aud": "combine"}, "user"},
		"person of a client": {"sub", map[string]any{"client_id": "x", "aud": "x"}, "user"},
	} {
		if got := oidcIdentityType(c.subject, c.claims); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

// Tokens as Pocket ID v2 issues them.
func TestOIDCProvider_PocketIDTokens(t *testing.T) {
	idp := newTestIdP(t)
	p := newTestProvider(t, OIDCConfig{Issuer: idp.server.URL})
	claims := func(extra map[string]any) map[string]any {
		out := claimsFor(idp.server.URL, "combine")
		maps.Copy(out, extra)
		return out
	}

	id, err := p.Validate(t.Context(), idp.sign(t, claims(map[string]any{"type": "id-token", "preferred_username": "alice", "name": "Alice"})))
	if err != nil || !id.IsHuman() || id.Username != "alice" || id.NameTrust != domain.NameClaimed || id.Principal.ID != "user-1" {
		t.Errorf("ID token: %+v, %v", id, err)
	}
	if _, err := p.Validate(t.Context(), idp.sign(t, claims(map[string]any{"type": "id-token", "aud": "other"}))); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("ID token for another audience: %v", err)
	}
	id, err = p.Validate(t.Context(), idp.sign(t, claims(nil)))
	if err != nil || !id.IsHuman() || id.Username != "" || id.CanonicalName() != "user-1" {
		t.Errorf("access token: %+v, %v", id, err)
	}
	// Whoever this is may have picked the name.
	id, err = p.Validate(t.Context(), idp.sign(t, claims(map[string]any{"type": "robot", "preferred_username": "alice"})))
	if err != nil || id.IsHuman() || id.NameTrust != domain.NameClaimed {
		t.Errorf("unrecognized type: %+v, %v", id, err)
	}
	id, err = p.Validate(t.Context(), idp.sign(t, claims(map[string]any{"type": "agent", "preferred_username": "bot"})))
	if err != nil || id.IsHuman() || id.NameTrust != domain.NameVouched {
		t.Errorf("agent: %+v, %v", id, err)
	}
}
