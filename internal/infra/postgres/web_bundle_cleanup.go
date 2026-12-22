package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func listRemovableWebBundles(ctx context.Context, q querier, keep int) ([]domain.WebBundleBuild, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT project_id, game_id, digest, uploaded_at FROM (
		   SELECT r.project_id, r.game_id, r.digest, MAX(r.uploaded_at) AS uploaded_at,
		     ROW_NUMBER() OVER (PARTITION BY r.project_id, r.game_id ORDER BY MAX(r.uploaded_at) DESC, r.digest) AS place
		   FROM web_bundle_receipts r
		   WHERE NOT EXISTS (SELECT 1 FROM web_bundle_promotions p
		     WHERE p.project_id = r.project_id AND p.app_id = r.game_id AND p.digest = r.digest)
		   GROUP BY r.project_id, r.game_id, r.digest) ranked
		 WHERE place > $1 ORDER BY uploaded_at, project_id, game_id, digest`, keep)
	if err != nil {
		return nil, fmt.Errorf("list removable web bundles: %w", err)
	}
	defer rows.Close()
	var builds []domain.WebBundleBuild
	for rows.Next() {
		var b domain.WebBundleBuild
		var at int64
		if err := rows.Scan(&b.ProjectID, &b.AppID, &b.Digest, &at); err != nil {
			return nil, fmt.Errorf("scan removable web bundle: %w", err)
		}
		b.UploadedAt = time.Unix(at, 0).UTC()
		builds = append(builds, b)
	}
	return builds, rows.Err()
}

func deleteWebBundleOfApp(ctx context.Context, q querier, projectID, appID, digest string) ([]domain.WebBundleContent, error) {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM web_bundle_receipts WHERE project_id = $1 AND game_id = $2 AND digest = $3`,
		projectID, appID, digest); err != nil {
		return nil, fmt.Errorf("delete web bundle receipts: %w", err)
	}
	var users int
	if err := q.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM web_bundle_receipts WHERE project_id = $1 AND digest = $2) +
		        (SELECT COUNT(*) FROM web_bundle_promotions WHERE project_id = $3 AND digest = $4)`,
		projectID, digest, projectID, digest).Scan(&users); err != nil {
		return nil, fmt.Errorf("find apps with web bundle: %w", err)
	}
	if users > 0 {
		return nil, nil
	}
	freed, err := deleteWebBundleObjects(ctx, q, projectID, digest)
	if err != nil {
		return nil, err
	}
	// Named explicitly: SQLite only cascades on connections with foreign keys on.
	for _, query := range []string{
		`DELETE FROM web_bundle_contents WHERE project_id = $1 AND digest = $2`,
		`DELETE FROM web_bundles WHERE project_id = $1 AND digest = $2`,
	} {
		if _, err := q.ExecContext(ctx, query, projectID, digest); err != nil {
			return nil, fmt.Errorf("delete web bundle: %w", err)
		}
	}
	return freed, nil
}

// deleteWebBundleObjects deletes the objects that only this bundle uses.
func deleteWebBundleObjects(ctx context.Context, q querier, projectID, digest string) ([]domain.WebBundleContent, error) {
	rows, err := q.QueryContext(ctx,
		`DELETE FROM web_bundle_objects WHERE project_id = $1
		 AND sha256 IN (SELECT sha256 FROM web_bundle_contents WHERE project_id = $2 AND digest = $3)
		 AND NOT EXISTS (SELECT 1 FROM web_bundle_contents c WHERE c.project_id = web_bundle_objects.project_id AND c.sha256 = web_bundle_objects.sha256 AND c.digest <> $4)
		 AND NOT EXISTS (SELECT 1 FROM web_bundle_upload_contents c WHERE c.project_id = web_bundle_objects.project_id AND c.sha256 = web_bundle_objects.sha256)
		 RETURNING sha256, size`, projectID, projectID, digest, digest)
	if err != nil {
		return nil, fmt.Errorf("delete web bundle objects: %w", err)
	}
	defer rows.Close()
	var freed []domain.WebBundleContent
	for rows.Next() {
		var c domain.WebBundleContent
		if err := rows.Scan(&c.SHA256, &c.Size); err != nil {
			return nil, fmt.Errorf("scan deleted web bundle object: %w", err)
		}
		freed = append(freed, c)
	}
	return freed, rows.Err()
}

// Store methods.

func (s *Store) ListRemovableWebBundles(ctx context.Context, keep int) ([]domain.WebBundleBuild, error) {
	return listRemovableWebBundles(ctx, s.q(), keep)
}

func (s *Store) DeleteWebBundleOfApp(ctx context.Context, projectID, appID, digest string) ([]domain.WebBundleContent, error) {
	return deleteWebBundleOfApp(ctx, s.q(), projectID, appID, digest)
}

// txStore methods.

func (ts *txStore) ListRemovableWebBundles(ctx context.Context, keep int) ([]domain.WebBundleBuild, error) {
	return listRemovableWebBundles(ctx, ts.q(), keep)
}

func (ts *txStore) DeleteWebBundleOfApp(ctx context.Context, projectID, appID, digest string) ([]domain.WebBundleContent, error) {
	return deleteWebBundleOfApp(ctx, ts.q(), projectID, appID, digest)
}
