package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestWebhooks(t *testing.T) {
	s := mustOpen(t)
	repoID := storetest.Webhooks(t, s)

	// Rows from before the format column get the legacy format.
	res, err := s.db.ExecContext(t.Context(),
		`INSERT INTO webhooks (repo_id, url, content_type) VALUES (?, 'https://example.com/old', 0)`, repoID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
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
