package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Two processes that read and then write in a transaction wait for each other
// instead of failing with "database is locked".
func TestConcurrentTransactions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "combine.db")
	var stores []*Store
	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stores = append(stores, s)
	}

	const key, each = "test_counter", 100
	var wg sync.WaitGroup
	for _, s := range stores {
		wg.Go(func() {
			for range each {
				if err := s.Transaction(t.Context(), func(tx domain.Store) error { return increment(t.Context(), tx, key) }); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if got, err := stores[0].GetSetting(t.Context(), key); err != nil || got != strconv.Itoa(2*each) {
		t.Errorf("counter = %q, %v; want %d", got, err, 2*each)
	}
}

func increment(ctx context.Context, tx domain.Store, key string) error {
	v, err := tx.GetSetting(ctx, key)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	n, _ := strconv.Atoi(v)
	return tx.SetSetting(ctx, key, strconv.Itoa(n+1))
}
