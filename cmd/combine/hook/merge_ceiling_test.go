package hook

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

// The hook knows a repository by the name that the push started with. If that
// name is gone when it runs, the push of an agent to main is refused.
func TestPreReceiveMergeCeilingRepoGone(t *testing.T) {
	for name, tt := range map[string]struct {
		change  func(context.Context, *backend.Backend) error
		wantErr error
	}{
		"unchanged": {func(context.Context, *backend.Backend) error { return nil }, domain.ErrMergeCeiling},
		"renamed":   {func(ctx context.Context, be *backend.Backend) error { return be.RenameRepository(ctx, "app", "moved") }, domain.ErrRepoNotFound},
		"deleted":   {func(ctx context.Context, be *backend.Backend) error { return be.DeleteRepository(ctx, "app") }, domain.ErrRepoNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := sqlite.Open("")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			// The webhook of a rename reads the configuration and the caller.
			ctx := config.WithContext(domain.WithStoreContext(t.Context(), st), &config.Config{})
			owner, err := st.UpsertIdentity(ctx, "owner", "owner", "owner", domain.IdentityTypeUser)
			if err != nil {
				t.Fatal(err)
			}
			ctx = domain.WithIdentityContext(ctx, owner)
			var logs bytes.Buffer
			be := backend.New(ctx, st, backend.BackendConfig{DataDir: dir, Ports: testports.New(dir)}, log.New(&logs))
			repo, err := be.CreateRepository(ctx, "app", owner, domain.RepoOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := be.SetMergeCeiling(ctx, repo.ID, domain.MergeCeilingHuman, 0); err != nil {
				t.Fatal(err)
			}
			if err := tt.change(ctx, be); err != nil {
				t.Fatal(err)
			}

			t.Setenv(hooks.PersonEnv, "false")
			var out bytes.Buffer
			push := []domain.HookArg{{OldSha: strings.Repeat("0", 40), NewSha: strings.Repeat("a", 40), RefName: "refs/heads/main"}}
			if err := enforceMergeCeiling(ctx, be, "app", push, &out); !errors.Is(err, tt.wantErr) {
				t.Errorf("push = %v, want %v", err, tt.wantErr)
			}
			if !strings.Contains(out.String(), "merge policy: cannot push refs/heads/main to app") {
				t.Errorf("the pusher is told %q", out.String())
			}
		})
	}
}
