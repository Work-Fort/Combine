package auth

import "testing"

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
		"service account":           {map[string]any{"clientHost": "192.0.2.1", "preferred_username": "alice"}, "service"},
	} {
		if got := oidcIdentityType("sub", c.claims); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
