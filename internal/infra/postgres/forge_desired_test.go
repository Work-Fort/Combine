package postgres

import (
	"os"
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestForgeDesired(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(t.Context(), "DELETE FROM repos WHERE name LIKE 'forge-desired-%'"); err != nil {
		t.Fatal(err)
	}
	storetest.ForgeDesired(t, s)
}
