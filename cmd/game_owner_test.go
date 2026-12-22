package cmd

import (
	"io"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/localseed"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// Only a local server without a Hive has an owner who may open every game.
func TestLocalGameOwner(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close() //nolint: errcheck
	if err := st.CreatePolicyRevision(t.Context(), &domain.PolicyRevision{
		Revision: 1, PolicyJSON: `{"groups": {"super_admin": ["owner"]}}`, CreatedBy: "local-seed", Note: localseed.Schema,
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		local bool
		hive  string
		want  string
	}{
		{true, "", "owner"},
		{true, "https://hive.example.com", ""},
		{false, "", ""},
		{false, "https://hive.example.com", ""},
	} {
		cfg := &config.Config{LocalMode: c.local}
		cfg.Hive.URL = c.hive
		if got, err := localGameOwner(t.Context(), cfg, st, log.New(io.Discard)); err != nil || got != c.want {
			t.Errorf("local mode %t, Hive %q: owner = %q, %v; want %q", c.local, c.hive, got, err, c.want)
		}
	}
}
