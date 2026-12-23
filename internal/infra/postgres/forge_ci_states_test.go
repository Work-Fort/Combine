package postgres

import (
	"os"
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestForgeCIStates(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(t.Context(), "DELETE FROM repos WHERE name LIKE 'forge-ci-state-%'"); err != nil {
		t.Fatal(err)
	}
	storetest.ForgeCIStates(t, s)
}
