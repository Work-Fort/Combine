package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestForcePublishAudit(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(t.Context(), "DELETE FROM force_publish_audit"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	started := time.Unix(1700000000, 0).UTC()
	want := domain.ForcePublish{
		ID: "audit-1", ActorID: "id", ActorName: "alice", Repo: "org/audited", UpstreamURL: "https://github.com/org/app.git",
		Branch: "feat", UpstreamBranch: "pr/feat", OldSHA: "old", NewSHA: "new", Result: domain.ForcePublishPending, StartedAt: started,
	}
	check := func() {
		t.Helper()
		got, err := s.ListForcePublishes(ctx, "org/audited")
		if err != nil || len(got) != 1 || *got[0] != want {
			t.Fatalf("records = %+v, %v, want one %+v", got, err, want)
		}
	}
	if err := s.CreateForcePublish(ctx, &want); err != nil {
		t.Fatal(err)
	}
	check()

	want.Result, want.FinishedAt = domain.ForcePublishPushed, started.Add(time.Second)
	if err := s.FinishForcePublish(ctx, want.ID, want.Result, want.FinishedAt); err != nil {
		t.Fatal(err)
	}
	check()
	if err := s.FinishForcePublish(ctx, "unknown", want.Result, started); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("finishing an unknown record = %v, want ErrNotFound", err)
	}

	repo := &domain.Repo{Name: "org/force-setting", UpstreamAllowTrunkForcePush: true}
	_ = s.DeleteRepoByName(ctx, repo.Name)
	if err := s.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		repo.UpstreamAllowTrunkForcePush = on
		if err := s.UpdateRepo(ctx, repo); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetRepoByName(ctx, repo.Name); err != nil || got.UpstreamAllowTrunkForcePush != on {
			t.Fatalf("repo = %+v, %v, want UpstreamAllowTrunkForcePush=%t", got, err, on)
		}
	}
}
