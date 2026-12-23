package postgres

import (
	"os"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestWebhooks(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(t.Context(), "DELETE FROM repos WHERE name = 'webhook-format'"); err != nil {
		t.Fatal(err)
	}
	repoID := storetest.Webhooks(t, s)

	// Rows from before the format column get the legacy format.
	var id int64
	if err := s.db.QueryRowContext(t.Context(),
		`INSERT INTO webhooks (repo_id, url, content_type) VALUES ($1, 'https://example.com/old', 0) RETURNING id`,
		repoID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	w, err := s.GetWebhookByID(t.Context(), repoID, id)
	if err != nil {
		t.Fatal(err)
	}
	if w.Format != domain.WebhookFormatLegacy {
		t.Errorf("format = %q, want legacy", w.Format)
	}
}
