package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestPolicyBundles(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	st, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.ExecContext(t.Context(), "UPDATE policy_bundles SET data = '', checked_at = 0, last_attempt_at = 0, last_error = ''"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	t0 := time.Unix(1700000000, 0).UTC()
	t1 := t0.Add(time.Minute)
	expect := func(want domain.PolicyBundles) {
		t.Helper()
		if got, err := st.GetPolicyBundles(ctx); err != nil || *got != want {
			t.Fatalf("bundles = %+v, %v\nwant %+v", got, err, want)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	expect(domain.PolicyBundles{})
	must(st.RecordPolicyBundlesFailure(ctx, "down", t0))
	expect(domain.PolicyBundles{LastAttemptAt: t0, LastError: "down"})
	must(st.ReplacePolicyBundles(ctx, "{\"✓\"}", t0))
	expect(domain.PolicyBundles{Data: "{\"✓\"}", CheckedAt: t0, LastAttemptAt: t0})
	// A failure keeps the copy and its age.
	must(st.RecordPolicyBundlesFailure(ctx, "down", t1))
	want := domain.PolicyBundles{Data: "{\"✓\"}", CheckedAt: t0, LastAttemptAt: t1, LastError: "down"}
	expect(want)

	fail := errors.New("fail")
	if err := st.Transaction(ctx, func(tx domain.Store) error {
		must(tx.ReplacePolicyBundles(ctx, "{}", t1))
		return fail
	}); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	expect(want)
}
