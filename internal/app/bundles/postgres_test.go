package bundles

import (
	"database/sql"
	"testing"
)

// resetPostgres empties what the tests use. The store's adapter registers the
// driver.
func resetPostgres(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `TRUNCATE web_bundle_visibility, web_bundle_promotions, web_bundle_objects, web_bundles, web_bundle_contents, web_bundle_receipts, web_bundle_uploads, web_bundle_upload_contents`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `DELETE FROM settings WHERE key LIKE 'web_bundle_%'`); err != nil {
		t.Fatal(err)
	}
}
