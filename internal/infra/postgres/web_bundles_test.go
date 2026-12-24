package postgres

import (
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Uploads and receipts from before migration 20 stay, without a caller. New
// ones keep the caller and the owner.
func TestWebBundleUploaderMigration(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	st, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, table := range []string{"web_bundle_upload_contents", "web_bundle_uploads", "web_bundle_receipts", "web_bundle_contents", "web_bundles"} {
		if _, err := st.db.ExecContext(t.Context(), "DELETE FROM "+table); err != nil {
			t.Fatal(err)
		}
	}
	if err := goose.DownTo(st.db, "migrations", 19); err != nil {
		t.Fatal(err)
	}
	// Leave the schema complete for other tests, whatever happens here.
	defer func() {
		if err := goose.Up(st.db, "migrations"); err != nil {
			t.Error(err)
		}
	}()
	for _, q := range []string{
		`INSERT INTO web_bundle_uploads (id, project_id, game_id, job_id, source_sha, digest, manifest, created_at, expires_at)
		 VALUES ('upl_old', 'prj', 'app', 'old', 'sha', 'dig', '{}', 1, 2)`,
		`INSERT INTO web_bundles (project_id, digest, manifest, created_at) VALUES ('prj', 'dig', '{}', 1)`,
		`INSERT INTO web_bundle_receipts (project_id, game_id, job_id, upload_id, source_sha, digest, uploaded_at)
		 VALUES ('prj', 'app', 'done', 'upl_done', 'sha', 'dig', 1)`,
	} {
		if _, err := st.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := goose.Up(st.db, "migrations"); err != nil {
		t.Fatal(err)
	}

	var nulls int
	if err := st.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM web_bundle_uploads
		WHERE caller IS NULL AND owner_kind IS NULL AND owner_id IS NULL`).Scan(&nulls); err != nil || nulls != 1 {
		t.Errorf("old uploads without a caller = %d, %v", nulls, err)
	}
	if u, err := st.GetWebBundleUpload(t.Context(), "upl_old"); err != nil || u.JobID != "old" || u.WebBundleUploader != (domain.WebBundleUploader{}) {
		t.Errorf("old upload = %+v, %v", u, err)
	}
	if r, err := st.GetWebBundleReceiptByUpload(t.Context(), "upl_done"); err != nil || r.JobID != "done" || r.WebBundleUploader != (domain.WebBundleUploader{}) {
		t.Errorf("old receipt = %+v, %v", r, err)
	}

	for id, by := range map[string]domain.WebBundleUploader{
		"upl_self":  {Caller: "sub-ops"},
		"upl_owner": {Caller: "sub-bot", Owner: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-ann"}},
	} {
		job := domain.WebBundleJob{ProjectID: "prj", AppID: "app", JobID: id}
		if err := st.CreateWebBundleUpload(t.Context(), &domain.WebBundleUpload{ID: id, WebBundleJob: job, WebBundleUploader: by, CreatedAt: time.Now(), ExpiresAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if u, err := st.GetWebBundleUpload(t.Context(), id); err != nil || u.WebBundleUploader != by {
			t.Errorf("upload = %+v, %v; want %+v", u, err, by)
		}
		if err := st.CreateWebBundleReceipt(t.Context(), &domain.WebBundleReceipt{WebBundleJob: job, WebBundleUploader: by, UploadID: id, Digest: "dig", UploadedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if r, err := st.GetWebBundleReceipt(t.Context(), job); err != nil || r.WebBundleUploader != by {
			t.Errorf("receipt = %+v, %v; want %+v", r, err, by)
		}
	}
}

// A channel that was open to everyone signed in before migration 29 becomes a
// release channel. Others keep the default for their name.
func TestWebBundleChannelKindMigration(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	st, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.ExecContext(t.Context(), "DELETE FROM web_bundle_visibility"); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownTo(st.db, "migrations", 28); err != nil {
		t.Fatal(err)
	}
	// Leave the schema complete for other tests, whatever happens here.
	defer func() {
		if err := goose.Up(st.db, "migrations"); err != nil {
			t.Error(err)
		}
	}()
	if _, err := st.db.ExecContext(t.Context(), `INSERT INTO web_bundle_visibility
		(project_id, app_id, channel, revision, visibility, changed_by, changed_by_name, changed_at) VALUES
		('prj', 'app', 'open', 1, 'team', 's', 'n', 1), ('prj', 'app', 'open', 2, 'signed_in', 's', 'n', 2),
		('prj', 'app', 'closed', 1, 'signed_in', 's', 'n', 1), ('prj', 'app', 'closed', 2, 'team', 's', 'n', 2),
		('prj', 'app', 'live', 1, 'team', 's', 'n', 1), ('prj', 'app2', 'closed', 1, 'signed_in', 's', 'n', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(st.db, "migrations"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ app, channel, visibility, kind string }{
		{"app", "open", domain.VisibilitySignedIn, domain.ChannelRelease},
		{"app", "closed", domain.VisibilityTeam, domain.ChannelTest},
		{"app", "live", domain.VisibilityTeam, domain.ChannelRelease},
		{"app2", "closed", domain.VisibilitySignedIn, domain.ChannelRelease},
	} {
		c := domain.WebBundleChannel{ProjectID: "prj", AppID: want.app, Channel: want.channel}
		if v, err := st.GetWebBundleVisibility(t.Context(), c); err != nil || v.Visibility != want.visibility || c.KindOr(v.Kind) != want.kind {
			t.Errorf("%s of %s = %+v, %v; want %s, %s", want.channel, want.app, v, err, want.visibility, want.kind)
		}
	}
}
