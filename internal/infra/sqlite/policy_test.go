package sqlite

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestPolicyRevisions(t *testing.T) {
	st, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	testPolicyRevisions(t, st)
}

func testPolicyRevisions(t *testing.T, st domain.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.GetLatestPolicyRevision(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("empty latest: %v", err)
	}
	if n, err := st.GetLatestPolicyRevisionNumber(ctx); err != nil || n != 0 {
		t.Fatalf("empty number: %d, %v", n, err)
	}
	for i := int64(1); i <= 2; i++ {
		rev := &domain.PolicyRevision{Revision: i, PolicyJSON: "{}", SHA256: "h", CreatedBy: "me", Note: "n", RolledBackFrom: i - 1}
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
	if one, err := st.GetPolicyRevision(ctx, 1); err != nil || one.Note != "n" || one.RolledBackFrom != 0 {
		t.Fatalf("revision 1 = %+v, %v", one, err)
	}
	list, err := st.ListPolicyRevisions(ctx)
	if err != nil || len(list) != 2 || list[0].Revision != 2 || list[0].RolledBackFrom != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
}
