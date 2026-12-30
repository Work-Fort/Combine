package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Identities checks that simultaneous first sign-ins of one identity all
// succeed, and that no identity can take the username of another.
func Identities(t *testing.T, st domain.Store) {
	t.Helper()
	direct := func(ctx context.Context, id, username string) error {
		got, err := st.UpsertIdentity(ctx, id, username, username, domain.IdentityTypeUser)
		if err == nil && (got.ID != id || got.Username != username) {
			return fmt.Errorf("stored %+v, want id %q and username %q", got, id, username)
		}
		return err
	}
	inTx := func(ctx context.Context, id, username string) error {
		return st.Transaction(ctx, func(tx domain.Store) error {
			_, err := tx.UpsertIdentity(ctx, id, username, username, domain.IdentityTypeUser)
			if err != nil && !errors.Is(err, domain.ErrAlreadyExists) {
				return err
			}
			// The transaction must stay usable, also after a refused name.
			if _, lookupErr := tx.GetIdentityByUsername(ctx, username); lookupErr != nil {
				return fmt.Errorf("lookup after the upsert (%v): %w", err, lookupErr)
			}
			return err
		})
	}

	for name, upsert := range map[string]func(ctx context.Context, id, username string) error{
		"direct": direct, "transaction": inTx,
	} {
		t.Run("identities/"+name, func(t *testing.T) {
			ctx := t.Context()
			// The race is narrow, so it takes many rounds to hit it.
			const rounds, callers = 100, 16
			for range rounds {
				id := uuid.NewString()
				username := "name-" + id
				for i, err := range together(callers, func(int) error { return upsert(ctx, id, username) }) {
					if err != nil {
						t.Fatalf("simultaneous first sign-in %d: %v", i, err)
					}
				}
				if err := upsert(ctx, "other-"+id, username); !errors.Is(err, domain.ErrAlreadyExists) {
					t.Fatalf("another id with a taken username: %v, want ErrAlreadyExists", err)
				}
				if got, err := st.GetIdentityByUsername(ctx, username); err != nil || got.ID != id {
					t.Fatalf("holder of the username = %+v, %v, want id %q", got, err, id)
				}
			}

			// Different new ids that claim one username: exactly one gets it.
			for range rounds {
				username := "contested-" + uuid.NewString()
				won := 0
				for i, err := range together(callers, func(i int) error {
					return upsert(ctx, fmt.Sprintf("%s-%d", username, i), username)
				}) {
					switch {
					case err == nil:
						won++
					case !errors.Is(err, domain.ErrAlreadyExists):
						t.Fatalf("claim %d: %v, want ErrAlreadyExists", i, err)
					}
				}
				if won != 1 {
					t.Fatalf("%d ids got the same username, want 1", won)
				}
			}
		})
	}

	t.Run("identities/rename", func(t *testing.T) {
		ctx := t.Context()
		a, b := uuid.NewString(), uuid.NewString()
		for _, id := range []string{a, b} {
			if err := direct(ctx, id, "name-"+id); err != nil {
				t.Fatal(err)
			}
		}
		if err := direct(ctx, b, "name-"+a); !errors.Is(err, domain.ErrAlreadyExists) {
			t.Fatalf("rename to a taken username: %v, want ErrAlreadyExists", err)
		}
		if err := direct(ctx, b, "renamed-"+b); err != nil {
			t.Fatalf("rename to a free username: %v", err)
		}
	})
}

// together runs fn n times at once and returns the errors by index.
func together(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = fn(i)
		})
	}
	close(start)
	wg.Wait()
	return errs
}
