package provisioning_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/postgres"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

const issuer = "https://id.example.test"

// repoState stands for the files of the only repository.
type repoState struct {
	domain.RepoFiles
	mu   sync.Mutex
	refs bool
	head string
}

func (r *repoState) HasRefs(context.Context, string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refs, nil
}

func (r *repoState) SetDefaultBranch(_ context.Context, _, branch string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.head = branch
	return nil
}

type rights bool

func (r *rights) MayStartRepo(context.Context, domain.Caller, string, string) bool { return bool(*r) }

func person(id string) domain.Caller {
	return domain.Caller{Subject: id, Username: "someone", AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: id}}
}

func change(ref, from, to string) provisioning.RefChange {
	return provisioning.RefChange{Ref: ref, Old: strings.Repeat(from, 40), New: strings.Repeat(to, 40)}
}

// onStores runs fn on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a disposable
// database, on PostgreSQL.
func onStores(t *testing.T, fn func(*testing.T, domain.Store)) {
	t.Run("sqlite", func(t *testing.T) {
		st, err := sqlite.Open(filepath.Join(t.TempDir(), "combine.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		fn(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
		}
		st, err := postgres.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		fn(t, st)
	})
}

// newRepo creates a repository like CreateRepo does for person-1.
func newRepo(t *testing.T, st domain.Store, name string, ceiling domain.MergeCeiling) int64 {
	t.Helper()
	repo := &domain.Repo{Name: name, ProjectID: "prj-1", Private: true}
	if err := st.Transaction(t.Context(), func(tx domain.Store) error {
		return errors.Join(tx.CreateRepo(t.Context(), repo),
			tx.SetMergeCeiling(t.Context(), domain.MergeCeilingChange{RepoID: repo.ID, Ceiling: ceiling}),
			tx.SetRepoOrigin(t.Context(), repo.ID, domain.RepoOrigin{Issuer: issuer, Subject: "person-1", Run: "r"}))
	}); err != nil {
		t.Fatal(err)
	}
	return repo.ID
}

func TestFirstPush(t *testing.T) {
	first := change("refs/heads/trunk", "0", "a")
	onStores(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		setUp := func(t *testing.T) (*provisioning.Pushes, *repoState, *rights, string, int64) {
			name := "first-" + uuid.NewString()
			files, may := &repoState{}, rights(true)
			id := newRepo(t, st, name, domain.MergeCeilingLead)
			t.Cleanup(func() { _ = st.DeleteRepoByName(context.Background(), name) })
			return provisioning.NewPushes(st, files, &may, issuer), files, &may, name, id
		}
		t.Run("who", func(t *testing.T) {
			p, _, may, name, id := setUp(t)
			agent := person("person-1")
			agent.Principal.Kind = domain.PrincipalAgent
			nameOnly := domain.Caller{Subject: "x", Username: "person-1"}
			for what, c := range map[string]domain.Caller{"another person": person("person-2"), "an agent": agent, "a name": nameOnly, "nobody": {}} {
				if p.MayStart(ctx, c, id) {
					t.Errorf("%s may start the repository", what)
				}
			}
			// A key of the creator proves whose it is, but not who holds it.
			for _, method := range []string{"ssh", "apikey", "mtls", "lfs-jwt", ""} {
				key, other := person("person-1"), person("person-2")
				key.AuthMethod, other.AuthMethod = method, method
				if p.MayStart(ctx, key, id) || !p.MustSignIn(ctx, key, id) || p.MustSignIn(ctx, other, id) {
					t.Errorf("a caller by %q may start it, or isn't told right", method)
				}
			}
			untyped := person("person-1")
			untyped.Type = ""
			if p.MayStart(ctx, untyped, id) {
				t.Error("a token that names no person may start it")
			}
			if !p.MayStart(ctx, person("person-1"), id) || p.MustSignIn(ctx, person("person-1"), id) {
				t.Error("the creator may not start it")
			}
			var none *provisioning.Pushes
			may2 := rights(true)
			if none.MayStart(ctx, person("person-1"), id) || provisioning.NewPushes(st, &repoState{}, &may2, "https://other.example.test").MayStart(ctx, person("person-1"), id) {
				t.Error("allowed for another issuer")
			}
			*may = false // the person left the team
			if p.MayStart(ctx, person("person-1"), id) {
				t.Error("allowed without the right to create")
			}
			*may = true
			if err := st.DeleteRepoByName(ctx, name); err != nil {
				t.Fatal(err)
			}
			if p.MayStart(ctx, person("person-1"), id) {
				t.Error("allowed for a repository that is gone")
			}
			if err := p.Begin(ctx, id, name, []provisioning.RefChange{first}, true); !errors.Is(err, domain.ErrRepoNotFound) {
				t.Errorf("a push into a removed repository: %v", err)
			}
			// Another one with the same name isn't the same repository, and has no
			// right unless it was created for the person too.
			if err := st.CreateRepo(ctx, &domain.Repo{Name: name, ProjectID: "prj-1"}); err != nil {
				t.Fatal(err)
			}
			again, err := st.GetRepoByName(ctx, name)
			if err != nil || again.ID == id {
				t.Fatalf("remade = %+v, %v", again, err)
			}
			if p.MayStart(ctx, person("person-1"), again.ID) {
				t.Error("an ordinary repository has the right of the removed one")
			}
			if err := st.DeleteRepoByName(ctx, name); err != nil {
				t.Fatal(err)
			}
			if remade := newRepo(t, st, name, domain.MergeCeilingLead); !p.MayStart(ctx, person("person-1"), remade) {
				t.Error("the remade repository has no right of its own")
			}
		})
		t.Run("upstream only", func(t *testing.T) {
			name := "first-" + uuid.NewString()
			id := newRepo(t, st, name, domain.MergeCeilingUpstream)
			t.Cleanup(func() { _ = st.DeleteRepoByName(context.Background(), name) })
			may := rights(true)
			if provisioning.NewPushes(st, &repoState{}, &may, issuer).MayStart(ctx, person("person-1"), id) {
				t.Error("allowed")
			}
		})
		t.Run("what", func(t *testing.T) {
			p, files, _, name, id := setUp(t)
			for what, push := range map[string][]provisioning.RefChange{
				"a tag":        {change("refs/tags/v1", "0", "a")},
				"another ref":  {change("refs/notes/x", "0", "a")},
				"no name":      {change("refs/heads/", "0", "a")},
				"a delete":     {change("refs/heads/trunk", "a", "0")},
				"an update":    {change("refs/heads/trunk", "b", "a")},
				"two branches": {first, change("refs/heads/x", "0", "a")},
				"and a tag":    {first, change("refs/tags/v1", "0", "a")},
				"nothing":      {},
			} {
				if err := p.Begin(ctx, id, name, push, true); !errors.Is(err, domain.ErrFirstPush) || provisioning.IsFirstPush(push) {
					t.Errorf("%s: %v", what, err)
				}
			}
			files.refs = true
			if err := p.Begin(ctx, id, name, []provisioning.RefChange{first}, true); !errors.Is(err, domain.ErrFirstPush) {
				t.Errorf("into a repository with refs: %v", err)
			}
			files.refs = false
			if use, err := st.LockRepoUse(ctx, id); err != nil || use.Used || files.head != "" {
				t.Errorf("a refused push counts: %+v, %q, %v", use, files.head, err)
			}
			if err := p.Begin(ctx, id, name, []provisioning.RefChange{first}, true); err != nil || files.head != "trunk" {
				t.Errorf("the first push: %v, default branch %q", err, files.head)
			}
			// The same push again, after its answer was lost.
			if !p.MayStart(ctx, person("person-1"), id) {
				t.Error("it can't be repeated")
			}
			if err := p.Begin(ctx, id, name, []provisioning.RefChange{first}, true); err != nil {
				t.Errorf("repeated: %v", err)
			}
			if err := p.Begin(ctx, id, name, []provisioning.RefChange{change("refs/heads/other", "0", "b")}, true); !errors.Is(err, domain.ErrFirstPush) {
				t.Errorf("another one: %v", err)
			}
			if err := st.FinishFirstPush(ctx, id); err != nil {
				t.Fatal(err)
			}
			// Emptied, but it stays used.
			if p.MayStart(ctx, person("person-1"), id) {
				t.Error("the right came back")
			}
			if err := p.Begin(ctx, id, name, []provisioning.RefChange{first}, true); !errors.Is(err, domain.ErrFirstPush) || files.head != "trunk" {
				t.Errorf("after the end: %v", err)
			}
			if err := p.Begin(ctx, id, name, []provisioning.RefChange{first}, false); err != nil {
				t.Errorf("an ordinary push: %v", err)
			}
		})
		t.Run("two at once", func(t *testing.T) {
			p, files, _, name, id := setUp(t)
			errs := make([]error, 6)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Go(func() {
					errs[i] = p.Begin(ctx, id, name, []provisioning.RefChange{change(fmt.Sprint("refs/heads/b", i), "0", "a")}, true)
				})
			}
			wg.Wait()
			won := 0
			for i, err := range errs {
				switch {
				case err == nil:
					won++
					if files.head != fmt.Sprint("b", i) {
						t.Errorf("default branch %q, but b%d won", files.head, i)
					}
				case !errors.Is(err, domain.ErrFirstPush):
					t.Error(err)
				}
			}
			if won != 1 {
				t.Errorf("%d first pushes", won)
			}
		})
	})
}
