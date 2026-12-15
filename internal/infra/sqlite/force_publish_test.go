package sqlite

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestForcePublishAudit(t *testing.T) {
	s := mustOpen(t)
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
}
