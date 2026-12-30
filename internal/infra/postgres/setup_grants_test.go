package postgres

import (
	"os"
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestSetupGrants(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{
		"DELETE FROM setup_grants", "DELETE FROM setup_grant_rules", "DELETE FROM setup_grant_calls", "DELETE FROM setup_grant_events",
		"UPDATE setup_grant_state SET revision = 0",
	} {
		if _, err := s.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	storetest.SetupGrants(t, s)
}
