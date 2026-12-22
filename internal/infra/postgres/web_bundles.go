package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// webBundleLock is the key of the advisory lock behind LockWebBundles.
const webBundleLock = 0x77656262 // "webb"

func lockWebBundles(ctx context.Context, q querier) error {
	if _, err := q.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(webBundleLock)); err != nil {
		return fmt.Errorf("lock web bundles: %w", err)
	}
	return nil
}

const webBundleReceiptColumns = `project_id, game_id, job_id, upload_id, source_sha, digest, uploaded_at, caller, owner_kind, owner_id`

// scanWebBundleUploader sets u from nullable columns.
func scanWebBundleUploader(u *domain.WebBundleUploader, caller, kind, id sql.NullString) {
	u.Caller, u.Owner = caller.String, domain.Principal{Kind: kind.String, ID: id.String}
}

func scanWebBundleReceipt(row interface{ Scan(...any) error }) (*domain.WebBundleReceipt, error) {
	var r domain.WebBundleReceipt
	var at int64
	var caller, kind, id sql.NullString
	err := row.Scan(&r.ProjectID, &r.GameID, &r.JobID, &r.UploadID, &r.SourceSHA, &r.Digest, &at, &caller, &kind, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get web bundle receipt: %w", err)
	}
	scanWebBundleUploader(&r.WebBundleUploader, caller, kind, id)
	r.UploadedAt = time.Unix(at, 0).UTC()
	return &r, nil
}

func getWebBundleReceipt(ctx context.Context, q querier, job domain.WebBundleJob) (*domain.WebBundleReceipt, error) {
	return scanWebBundleReceipt(q.QueryRowContext(ctx,
		`SELECT `+webBundleReceiptColumns+` FROM web_bundle_receipts WHERE project_id = $1 AND game_id = $2 AND job_id = $3`,
		job.ProjectID, job.GameID, job.JobID))
}

func getWebBundleReceiptByUpload(ctx context.Context, q querier, uploadID string) (*domain.WebBundleReceipt, error) {
	return scanWebBundleReceipt(q.QueryRowContext(ctx,
		`SELECT `+webBundleReceiptColumns+` FROM web_bundle_receipts WHERE upload_id = $1`, uploadID))
}

func listWebBundleReceipts(ctx context.Context, q querier, projectID, appID string, after *domain.WebBundleReceiptPosition, limit int) ([]domain.WebBundleReceipt, error) {
	query := `SELECT ` + webBundleReceiptColumns + ` FROM web_bundle_receipts WHERE project_id = $1 AND game_id = $2`
	args := []any{projectID, appID, limit}
	if after != nil {
		query += ` AND (uploaded_at < $4 OR uploaded_at = $4 AND (digest > $5 OR digest = $5 AND job_id > $6))`
		args = append(args, after.UploadedAt.Unix(), after.Digest, after.JobID)
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY uploaded_at DESC, digest, job_id LIMIT $3`, args...)
	if err != nil {
		return nil, fmt.Errorf("list web bundle receipts: %w", err)
	}
	defer rows.Close()
	var receipts []domain.WebBundleReceipt
	for rows.Next() {
		r, err := scanWebBundleReceipt(rows)
		if err != nil {
			return nil, err
		}
		receipts = append(receipts, *r)
	}
	return receipts, rows.Err()
}

func createWebBundleReceipt(ctx context.Context, q querier, r *domain.WebBundleReceipt) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO web_bundle_receipts (`+webBundleReceiptColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		r.ProjectID, r.GameID, r.JobID, r.UploadID, r.SourceSHA, r.Digest, r.UploadedAt.Unix(),
		nullString(r.Caller), nullString(r.Owner.Kind), nullString(r.Owner.ID))
	if isUniqueViolation(err) {
		return domain.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("insert web bundle receipt: %w", err)
	}
	return nil
}

func createWebBundle(ctx context.Context, q querier, b *domain.WebBundle, contents []domain.WebBundleContent) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO web_bundles (project_id, digest, manifest, created_at) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
		b.ProjectID, b.Digest, b.Manifest, b.CreatedAt.Unix()); err != nil {
		return fmt.Errorf("insert web bundle: %w", err)
	}
	for _, c := range contents {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO web_bundle_contents (project_id, digest, sha256) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			b.ProjectID, b.Digest, c.SHA256); err != nil {
			return fmt.Errorf("insert web bundle content: %w", err)
		}
	}
	return nil
}

func getWebBundleOfApp(ctx context.Context, q querier, projectID, appID, digest string) (*domain.WebBundle, error) {
	var b domain.WebBundle
	var created int64
	err := q.QueryRowContext(ctx,
		`SELECT b.project_id, b.digest, b.manifest, b.created_at FROM web_bundles b
		 WHERE b.project_id = $1 AND b.digest = $2 AND EXISTS (SELECT 1 FROM web_bundle_receipts r
		   WHERE r.project_id = b.project_id AND r.digest = b.digest AND r.game_id = $3)`,
		projectID, digest, appID).Scan(&b.ProjectID, &b.Digest, &b.Manifest, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get web bundle: %w", err)
	}
	b.CreatedAt = time.Unix(created, 0).UTC()
	return &b, nil
}

const selectWebBundleUpload = `SELECT id, project_id, game_id, job_id, source_sha, digest, manifest, created_at, expires_at, caller, owner_kind, owner_id FROM web_bundle_uploads `

func scanWebBundleUpload(ctx context.Context, q querier, row *sql.Row) (*domain.WebBundleUpload, error) {
	var u domain.WebBundleUpload
	var created, expires int64
	var caller, kind, id sql.NullString
	err := row.Scan(&u.ID, &u.ProjectID, &u.GameID, &u.JobID, &u.SourceSHA, &u.Digest, &u.Manifest, &created, &expires, &caller, &kind, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get web bundle upload: %w", err)
	}
	scanWebBundleUploader(&u.WebBundleUploader, caller, kind, id)
	u.CreatedAt, u.ExpiresAt = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()

	rows, err := q.QueryContext(ctx,
		`SELECT c.sha256, c.size, o.sha256 IS NOT NULL FROM web_bundle_upload_contents c
		 LEFT JOIN web_bundle_objects o ON o.project_id = c.project_id AND o.sha256 = c.sha256
		 WHERE c.upload_id = $1 ORDER BY c.sha256`, u.ID)
	if err != nil {
		return nil, fmt.Errorf("list web bundle upload contents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c domain.WebBundleContent
		if err := rows.Scan(&c.SHA256, &c.Size, &c.Stored); err != nil {
			return nil, fmt.Errorf("scan web bundle upload content: %w", err)
		}
		u.Files = append(u.Files, c)
	}
	return &u, rows.Err()
}

func getWebBundleUpload(ctx context.Context, q querier, id string) (*domain.WebBundleUpload, error) {
	return scanWebBundleUpload(ctx, q, q.QueryRowContext(ctx, selectWebBundleUpload+`WHERE id = $1`, id))
}

func getWebBundleUploadByJob(ctx context.Context, q querier, job domain.WebBundleJob) (*domain.WebBundleUpload, error) {
	return scanWebBundleUpload(ctx, q, q.QueryRowContext(ctx,
		selectWebBundleUpload+`WHERE project_id = $1 AND game_id = $2 AND job_id = $3`, job.ProjectID, job.GameID, job.JobID))
}

func createWebBundleUpload(ctx context.Context, q querier, u *domain.WebBundleUpload) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO web_bundle_uploads (id, project_id, game_id, job_id, source_sha, digest, manifest, created_at, expires_at, caller, owner_kind, owner_id)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		u.ID, u.ProjectID, u.GameID, u.JobID, u.SourceSHA, u.Digest, u.Manifest, u.CreatedAt.Unix(), u.ExpiresAt.Unix(),
		nullString(u.Caller), nullString(u.Owner.Kind), nullString(u.Owner.ID))
	if isUniqueViolation(err) {
		return domain.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("insert web bundle upload: %w", err)
	}
	for _, c := range u.Files {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO web_bundle_upload_contents (upload_id, project_id, sha256, size) VALUES ($1, $2, $3, $4)`,
			u.ID, u.ProjectID, c.SHA256, c.Size); err != nil {
			return fmt.Errorf("insert web bundle upload content: %w", err)
		}
	}
	return nil
}

func extendWebBundleUpload(ctx context.Context, q querier, id string, expiresAt time.Time) error {
	if _, err := q.ExecContext(ctx, `UPDATE web_bundle_uploads SET expires_at = $1 WHERE id = $2`, expiresAt.Unix(), id); err != nil {
		return fmt.Errorf("extend web bundle upload: %w", err)
	}
	return nil
}

func deleteWebBundleUpload(ctx context.Context, q querier, id string) error {
	for _, query := range []string{
		`DELETE FROM web_bundle_upload_contents WHERE upload_id = $1`,
		`DELETE FROM web_bundle_uploads WHERE id = $1`,
	} {
		if _, err := q.ExecContext(ctx, query, id); err != nil {
			return fmt.Errorf("delete web bundle upload: %w", err)
		}
	}
	return nil
}

func listExpiredWebBundleUploads(ctx context.Context, q querier, now time.Time) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM web_bundle_uploads WHERE expires_at <= $1 ORDER BY expires_at, id`, now.Unix())
	if err != nil {
		return nil, fmt.Errorf("list expired web bundle uploads: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan expired web bundle upload: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func hasWebBundleObject(ctx context.Context, q querier, projectID, sha256 string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM web_bundle_objects WHERE project_id = $1 AND sha256 = $2`, projectID, sha256).Scan(&n); err != nil {
		return false, fmt.Errorf("find web bundle object: %w", err)
	}
	return n > 0, nil
}

func createWebBundleObject(ctx context.Context, q querier, projectID, sha256 string, size int64, at time.Time) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO web_bundle_objects (project_id, sha256, size, created_at) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
		projectID, sha256, size, at.Unix()); err != nil {
		return fmt.Errorf("insert web bundle object: %w", err)
	}
	return nil
}

func deleteWebBundleObject(ctx context.Context, q querier, projectID, sha256 string) error {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM web_bundle_objects WHERE project_id = $1 AND sha256 = $2`, projectID, sha256); err != nil {
		return fmt.Errorf("delete web bundle object: %w", err)
	}
	return nil
}

func deleteUnusedWebBundleObject(ctx context.Context, q querier, projectID, sha256 string) error {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM web_bundle_objects WHERE project_id = $1 AND sha256 = $2
		 AND NOT EXISTS (SELECT 1 FROM web_bundle_contents c WHERE c.project_id = web_bundle_objects.project_id AND c.sha256 = web_bundle_objects.sha256)
		 AND NOT EXISTS (SELECT 1 FROM web_bundle_upload_contents c WHERE c.project_id = web_bundle_objects.project_id AND c.sha256 = web_bundle_objects.sha256)`,
		projectID, sha256); err != nil {
		return fmt.Errorf("delete unused web bundle object: %w", err)
	}
	return nil
}

func webBundleUsage(ctx context.Context, q querier) (int64, error) {
	var n int64
	if err := q.QueryRowContext(ctx,
		`SELECT CAST(
		   (SELECT COALESCE(SUM(size), 0) FROM web_bundle_objects) +
		   (SELECT COALESCE(SUM(c.size), 0) FROM web_bundle_upload_contents c
		    WHERE NOT EXISTS (SELECT 1 FROM web_bundle_objects o WHERE o.project_id = c.project_id AND o.sha256 = c.sha256))
		 AS BIGINT)`).Scan(&n); err != nil {
		return 0, fmt.Errorf("sum web bundle sizes: %w", err)
	}
	return n, nil
}

// Store methods.

func (s *Store) LockWebBundles(ctx context.Context) error {
	return lockWebBundles(ctx, s.q())
}

func (s *Store) GetWebBundleReceipt(ctx context.Context, job domain.WebBundleJob) (*domain.WebBundleReceipt, error) {
	return getWebBundleReceipt(ctx, s.q(), job)
}

func (s *Store) GetWebBundleReceiptByUpload(ctx context.Context, uploadID string) (*domain.WebBundleReceipt, error) {
	return getWebBundleReceiptByUpload(ctx, s.q(), uploadID)
}

func (s *Store) ListWebBundleReceipts(ctx context.Context, projectID, appID string, after *domain.WebBundleReceiptPosition, limit int) ([]domain.WebBundleReceipt, error) {
	return listWebBundleReceipts(ctx, s.q(), projectID, appID, after, limit)
}

func (s *Store) CreateWebBundleReceipt(ctx context.Context, r *domain.WebBundleReceipt) error {
	return createWebBundleReceipt(ctx, s.q(), r)
}

func (s *Store) GetWebBundleOfApp(ctx context.Context, projectID, appID, digest string) (*domain.WebBundle, error) {
	return getWebBundleOfApp(ctx, s.q(), projectID, appID, digest)
}

func (s *Store) CreateWebBundle(ctx context.Context, b *domain.WebBundle, contents []domain.WebBundleContent) error {
	return createWebBundle(ctx, s.q(), b, contents)
}

func (s *Store) GetWebBundleUpload(ctx context.Context, id string) (*domain.WebBundleUpload, error) {
	return getWebBundleUpload(ctx, s.q(), id)
}

func (s *Store) GetWebBundleUploadByJob(ctx context.Context, job domain.WebBundleJob) (*domain.WebBundleUpload, error) {
	return getWebBundleUploadByJob(ctx, s.q(), job)
}

func (s *Store) CreateWebBundleUpload(ctx context.Context, u *domain.WebBundleUpload) error {
	return createWebBundleUpload(ctx, s.q(), u)
}

func (s *Store) ExtendWebBundleUpload(ctx context.Context, id string, expiresAt time.Time) error {
	return extendWebBundleUpload(ctx, s.q(), id, expiresAt)
}

func (s *Store) DeleteWebBundleUpload(ctx context.Context, id string) error {
	return deleteWebBundleUpload(ctx, s.q(), id)
}

func (s *Store) ListExpiredWebBundleUploads(ctx context.Context, now time.Time) ([]string, error) {
	return listExpiredWebBundleUploads(ctx, s.q(), now)
}

func (s *Store) HasWebBundleObject(ctx context.Context, projectID, sha256 string) (bool, error) {
	return hasWebBundleObject(ctx, s.q(), projectID, sha256)
}

func (s *Store) CreateWebBundleObject(ctx context.Context, projectID, sha256 string, size int64, at time.Time) error {
	return createWebBundleObject(ctx, s.q(), projectID, sha256, size, at)
}

func (s *Store) DeleteWebBundleObject(ctx context.Context, projectID, sha256 string) error {
	return deleteWebBundleObject(ctx, s.q(), projectID, sha256)
}

func (s *Store) DeleteUnusedWebBundleObject(ctx context.Context, projectID, sha256 string) error {
	return deleteUnusedWebBundleObject(ctx, s.q(), projectID, sha256)
}

func (s *Store) WebBundleUsage(ctx context.Context) (int64, error) {
	return webBundleUsage(ctx, s.q())
}

// txStore methods.

func (ts *txStore) LockWebBundles(ctx context.Context) error {
	return lockWebBundles(ctx, ts.q())
}

func (ts *txStore) GetWebBundleReceipt(ctx context.Context, job domain.WebBundleJob) (*domain.WebBundleReceipt, error) {
	return getWebBundleReceipt(ctx, ts.q(), job)
}

func (ts *txStore) GetWebBundleReceiptByUpload(ctx context.Context, uploadID string) (*domain.WebBundleReceipt, error) {
	return getWebBundleReceiptByUpload(ctx, ts.q(), uploadID)
}

func (ts *txStore) ListWebBundleReceipts(ctx context.Context, projectID, appID string, after *domain.WebBundleReceiptPosition, limit int) ([]domain.WebBundleReceipt, error) {
	return listWebBundleReceipts(ctx, ts.q(), projectID, appID, after, limit)
}

func (ts *txStore) CreateWebBundleReceipt(ctx context.Context, r *domain.WebBundleReceipt) error {
	return createWebBundleReceipt(ctx, ts.q(), r)
}

func (ts *txStore) GetWebBundleOfApp(ctx context.Context, projectID, appID, digest string) (*domain.WebBundle, error) {
	return getWebBundleOfApp(ctx, ts.q(), projectID, appID, digest)
}

func (ts *txStore) CreateWebBundle(ctx context.Context, b *domain.WebBundle, contents []domain.WebBundleContent) error {
	return createWebBundle(ctx, ts.q(), b, contents)
}

func (ts *txStore) GetWebBundleUpload(ctx context.Context, id string) (*domain.WebBundleUpload, error) {
	return getWebBundleUpload(ctx, ts.q(), id)
}

func (ts *txStore) GetWebBundleUploadByJob(ctx context.Context, job domain.WebBundleJob) (*domain.WebBundleUpload, error) {
	return getWebBundleUploadByJob(ctx, ts.q(), job)
}

func (ts *txStore) CreateWebBundleUpload(ctx context.Context, u *domain.WebBundleUpload) error {
	return createWebBundleUpload(ctx, ts.q(), u)
}

func (ts *txStore) ExtendWebBundleUpload(ctx context.Context, id string, expiresAt time.Time) error {
	return extendWebBundleUpload(ctx, ts.q(), id, expiresAt)
}

func (ts *txStore) DeleteWebBundleUpload(ctx context.Context, id string) error {
	return deleteWebBundleUpload(ctx, ts.q(), id)
}

func (ts *txStore) ListExpiredWebBundleUploads(ctx context.Context, now time.Time) ([]string, error) {
	return listExpiredWebBundleUploads(ctx, ts.q(), now)
}

func (ts *txStore) HasWebBundleObject(ctx context.Context, projectID, sha256 string) (bool, error) {
	return hasWebBundleObject(ctx, ts.q(), projectID, sha256)
}

func (ts *txStore) CreateWebBundleObject(ctx context.Context, projectID, sha256 string, size int64, at time.Time) error {
	return createWebBundleObject(ctx, ts.q(), projectID, sha256, size, at)
}

func (ts *txStore) DeleteWebBundleObject(ctx context.Context, projectID, sha256 string) error {
	return deleteWebBundleObject(ctx, ts.q(), projectID, sha256)
}

func (ts *txStore) DeleteUnusedWebBundleObject(ctx context.Context, projectID, sha256 string) error {
	return deleteUnusedWebBundleObject(ctx, ts.q(), projectID, sha256)
}

func (ts *txStore) WebBundleUsage(ctx context.Context) (int64, error) {
	return webBundleUsage(ctx, ts.q())
}
