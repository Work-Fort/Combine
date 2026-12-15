package sqlite

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestSuperAdminAudit(t *testing.T) {
	s := mustOpen(t)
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
