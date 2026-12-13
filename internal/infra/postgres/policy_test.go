package postgres

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestPolicyRevisions(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	st, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if _, err := st.db.ExecContext(ctx, "DELETE FROM policy_revisions"); err != nil {
		t.Fatal(err)
	}

	for i := int64(1); i <= 2; i++ {
		rev := &domain.PolicyRevision{Revision: i, PolicyJSON: "{}", SHA256: "h", CreatedBy: "me", Note: "n"}
		if err := st.CreatePolicyRevision(ctx, rev); err != nil {
			t.Fatal(err)
		}
		if err := st.CreatePolicyRevision(ctx, rev); !errors.Is(err, domain.ErrPolicyConflict) {
			t.Fatalf("duplicate: %v", err)
		}
	}
	latest, err := st.GetLatestPolicyRevision(ctx)
	if err != nil || latest.Revision != 2 || latest.PolicyJSON != "{}" || latest.CreatedAt.IsZero() {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
	if n, err := st.GetLatestPolicyRevisionNumber(ctx); err != nil || n != 2 {
		t.Fatalf("number = %d, %v", n, err)
	}
	list, err := st.ListPolicyRevisions(ctx)
	if err != nil || len(list) != 2 || list[0].Revision != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
}
