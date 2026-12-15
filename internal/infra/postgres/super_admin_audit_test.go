package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestSuperAdminAudit(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(t.Context(), "DELETE FROM super_admin_audit"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	old := domain.SuperAdminAudit{
		ID: "a", ActorID: "id", ActorName: "alice", AuthMethod: "oidc", Action: "PUT /policy",
		Result: domain.SuperAdminAuditRefused, Detail: "no", PolicyRevision: 3, CreatedAt: time.Unix(1700000000, 0).UTC(),
	}
	recent := old
	recent.ID, recent.Result, recent.CreatedAt = "b", domain.SuperAdminAuditApplied, old.CreatedAt.Add(time.Second)

	if err := s.CreateSuperAdminAudit(ctx, &old); err != nil {
		t.Fatal(err)
	}
	// A record rolls back with the change it describes.
	fail := errors.New("fail")
	if err := s.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.CreateSuperAdminAudit(ctx, &recent); err != nil {
			return err
		}
		return fail
	}); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if err := s.CreateSuperAdminAudit(ctx, &recent); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListSuperAdminAudit(ctx, 10)
	if err != nil || len(got) != 2 || *got[0] != recent || *got[1] != old {
		t.Fatalf("records = %+v, %v", got, err)
	}
	if got, err := s.ListSuperAdminAudit(ctx, 1); err != nil || len(got) != 1 {
		t.Fatalf("limit ignored: %+v, %v", got, err)
	}
}
