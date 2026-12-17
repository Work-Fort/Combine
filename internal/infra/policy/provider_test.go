package policy_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// countingStore counts the policy revision reads.
type countingStore struct {
	domain.Store
	full, numbers atomic.Int64
}

func (s *countingStore) GetLatestPolicyRevision(ctx context.Context) (*domain.PolicyRevision, error) {
	s.full.Add(1)
	return s.Store.GetLatestPolicyRevision(ctx)
}

func (s *countingStore) GetLatestPolicyRevisionNumber(ctx context.Context) (int64, error) {
	s.numbers.Add(1)
	return s.Store.GetLatestPolicyRevisionNumber(ctx)
}

func TestProviderThrottlesRevisionLookupWithoutDatabasePolicy(t *testing.T) {
	for name, boot := range map[string]policy.Bootstrap{"none": {}, "bootstrap": {Admins: []string{"root"}}} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st, err := sqlite.Open("")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			cs := &countingStore{Store: st}
			provider := policy.NewProvider(cs, nil, boot)
			want := provider.Snapshot(ctx).Source
			if want == policy.SourceDatabase {
				t.Fatalf("source = %s", want)
			}
			for range 100 {
				if got := provider.Snapshot(ctx).Source; got != want {
					t.Fatalf("source = %s, want %s", got, want)
				}
			}
			if full, numbers := cs.full.Load(), cs.numbers.Load(); full != 1 || numbers > 1 {
				t.Errorf("%d full reads and %d number reads for 101 checks, want 1 and at most 1", full, numbers)
			}

			if _, err := policy.Save(ctx, st, mustParse(t, `{"combine":[]}`), 0, "t", ""); err != nil {
				t.Fatal(err)
			}
			provider.Invalidate()
			if got := provider.Snapshot(ctx).Source; got != policy.SourceDatabase {
				t.Errorf("after save: source = %s, want database", got)
			}
		})
	}
}
