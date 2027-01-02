package postgres

import (
	"os"
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestGitState(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, table := range []string{"git_repo_state", "git_refs", "git_packs", "git_pending_pushes", "object_deletions"} {
		if _, err := s.db.ExecContext(t.Context(), "DELETE FROM "+table); err != nil {
			t.Fatal(err)
		}
	}
	storetest.GitState(t, s)
}
