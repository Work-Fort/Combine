package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Events stored before migration 27 have no target branch and read as empty.
func TestUpstreamEventTargetBranchMigration(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	st, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	repo := &domain.Repo{Name: "target-branch-migration"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := st.db.ExecContext(context.Background(), "DELETE FROM repos WHERE id = $1", repo.ID); err != nil {
			t.Error(err)
		}
	}()
	if _, err := st.EnsureUpstreamFeed(t.Context(), repo.ID); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownTo(st.db, "migrations", 26); err != nil {
		t.Fatal(err)
	}
	// Leave the schema complete for other tests, whatever happens here.
	defer func() {
		if err := goose.Up(st.db, "migrations"); err != nil {
			t.Error(err)
		}
	}()
	if _, err := st.db.ExecContext(t.Context(), `INSERT INTO upstream_events
		(repo_id, seq, event_id, source, upstream_repo, type, action, result, occurred_at, recorded_at, backfill, actor, author_association, url, title, commit_sha, branch, head_repo, number, run_id, run_attempt, tag)
		VALUES ($1, 1, 'old', 'github', 'o/r', 'pull_request', 'merged', '', 1, 1, FALSE, '', '', '', '', '', 'feat', 'o/r', 7, 0, 0, '')`, repo.ID); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(st.db, "migrations"); err != nil {
		t.Fatal(err)
	}
	page, err := st.ListUpstreamEvents(t.Context(), repo.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].ID != "old" || page.Events[0].Branch != "feat" || page.Events[0].TargetBranch != "" {
		t.Errorf("events = %+v", page.Events)
	}
}
