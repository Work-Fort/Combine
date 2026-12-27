package backend

import (
	"context"
	"io"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

// pausedStore calls after once a repository has been read.
type pausedStore struct {
	domain.Store
	after func()
}

func (s *pausedStore) GetRepoByName(ctx context.Context, name string) (*domain.Repo, error) {
	r, err := s.Store.GetRepoByName(ctx, name)
	if after := s.after; after != nil {
		s.after = nil
		after()
	}
	return r, err
}

// A request that read the record before the change must not put it back.
func TestSetPrivateIsNotUndoneByTheCache(t *testing.T) {
	db, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := &pausedStore{Store: db}
	dir := t.TempDir()
	be := New(t.Context(), st, BackendConfig{Ports: testports.New(dir), DataDir: dir}, log.New(io.Discard))
	ctx := config.WithContext(domain.WithStoreContext(t.Context(), st), config.DefaultConfig())
	owner, err := st.UpsertIdentity(ctx, "id-owner", "owner", "Owner", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	ctx = domain.WithIdentityContext(ctx, owner)
	if _, err := be.CreateRepository(ctx, "app", owner, domain.RepoOptions{}); err != nil {
		t.Fatal(err)
	}
	be.cache.Delete("app")

	st.after = func() {
		if err := be.SetPrivate(ctx, "app", true); err != nil {
			t.Error(err)
		}
		be.cache.repos.Purge()
	}
	if _, err := be.Repository(ctx, "app"); err != nil {
		t.Fatal(err)
	}
	if r, err := be.Repository(ctx, "app"); err != nil || !r.Private {
		t.Errorf("after SetPrivate: %+v, %v", r, err)
	}
}
