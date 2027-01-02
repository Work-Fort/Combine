package backend

import (
	"context"
	"errors"
	"io"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/objectgit"
	"github.com/Work-Fort/Combine/internal/infra/objectstore"
	"github.com/Work-Fort/Combine/tests/testports"
	"github.com/Work-Fort/Combine/tests/teststore"
)

var errNoDelete = errors.New("can't delete")

// undeletable fails to delete the record of a repository, after everything else worked.
type undeletable struct{ domain.Store }

func (s undeletable) Transaction(ctx context.Context, fn func(domain.Store) error) error {
	return s.Store.Transaction(ctx, func(tx domain.Store) error { return fn(undeletable{tx}) })
}

func (undeletable) DeleteRepoByName(context.Context, string) error { return errNoDelete }

// Repositories that keep their state in the store are created, renamed and deleted in the
// transaction of their record.
func TestRepositoriesInObjectStorage(t *testing.T) {
	st := teststore.Open(t)
	engine, err := objectgit.New(objectstore.NewMemory(), domain.NoQuota{}, "fort", objectgit.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	repos := objectgit.NewRepositories(engine, st)
	ports := testports.New(t.TempDir())
	ports.Repos = repos
	newBackend := func(st domain.Store) *Backend {
		return New(t.Context(), st, BackendConfig{Ports: ports}, log.New(io.Discard))
	}
	be := newBackend(st)
	ctx := config.WithContext(domain.WithStoreContext(t.Context(), st), config.DefaultConfig())
	owner, err := st.UpsertIdentity(ctx, "id-owner", "owner", "Owner", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	ctx = domain.WithIdentityContext(ctx, owner)
	exists := func(name string, want bool) {
		t.Helper()
		if ok, err := repos.Exists(name); err != nil || ok != want {
			t.Errorf("%s exists: %v, %v", name, ok, err)
		}
	}

	if _, err := be.CreateRepository(ctx, "app", owner, domain.RepoOptions{Description: "one"}); err != nil {
		t.Fatal(err)
	}
	exists("app", true)
	if err := be.SetDescription(ctx, "app", "two"); err != nil {
		t.Error(err)
	}
	if err := be.RenameRepository(ctx, "app", "new"); err != nil {
		t.Fatal(err)
	}
	exists("app", false)
	exists("new", true)

	if err := newBackend(undeletable{st}).DeleteRepository(ctx, "new"); !errors.Is(err, errNoDelete) {
		t.Errorf("failed deletion: %v", err)
	}
	exists("new", true)
	if err := be.DeleteRepository(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	exists("new", false)
	if _, err := be.CreateRepository(ctx, "new", owner, domain.RepoOptions{}); err != nil {
		t.Errorf("create it again: %v", err)
	}
	exists("new", true)
}
