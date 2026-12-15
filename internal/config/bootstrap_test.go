package config

import "testing"

func TestParseBootstrapPrincipals(t *testing.T) {
	if got, err := parseBootstrapPrincipals("bootstrap admin", "a subject", []string{"a, b", "", "c"}); err != nil || len(got) != 3 {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{"*", "ops-*", "a*b", "ok,ops-*", "group:x", "team:x"} {
		if got, err := parseBootstrapPrincipals("bootstrap admin", "a subject", []string{bad}); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}
