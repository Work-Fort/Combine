package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func lfsUsage(ctx context.Context, q querier) (map[int64]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT repo_id, CAST(SUM(size) AS BIGINT) FROM lfs_objects GROUP BY repo_id`)
	if err != nil {
		return nil, fmt.Errorf("sum lfs object sizes: %w", err)
	}
	defer rows.Close()
	sizes := make(map[int64]int64)
	for rows.Next() {
		var repo, size int64
		if err := rows.Scan(&repo, &size); err != nil {
			return nil, fmt.Errorf("scan lfs usage: %w", err)
		}
		sizes[repo] = size
	}
	return sizes, rows.Err()
}

func eachWebBundleObjectUse(ctx context.Context, q querier, keep int, now time.Time, fn func(domain.WebBundleObjectUse) error) error {
	// The removable builds are those of listRemovableWebBundles.
	rows, err := q.QueryContext(ctx,
		`WITH builds AS (
		   SELECT r.project_id, r.game_id AS app_id, r.digest,
		     ROW_NUMBER() OVER (PARTITION BY r.project_id, r.game_id ORDER BY MAX(r.uploaded_at) DESC, r.digest) AS place
		   FROM web_bundle_receipts r
		   WHERE NOT EXISTS (SELECT 1 FROM web_bundle_promotions p
		     WHERE p.project_id = r.project_id AND p.app_id = r.game_id AND p.digest = r.digest)
		   GROUP BY r.project_id, r.game_id, r.digest
		 ), uses AS (
		   SELECT b.project_id, b.app_id, c.sha256, CASE WHEN b.place > $1 THEN 0 ELSE 1 END AS kept
		   FROM builds b JOIN web_bundle_contents c ON c.project_id = b.project_id AND c.digest = b.digest
		   UNION ALL
		   SELECT p.project_id, p.app_id, c.sha256, 1
		   FROM (SELECT DISTINCT project_id, app_id, digest FROM web_bundle_promotions) p
		   JOIN web_bundle_contents c ON c.project_id = p.project_id AND c.digest = p.digest
		   UNION ALL
		   SELECT u.project_id, u.game_id, c.sha256, 1
		   FROM web_bundle_uploads u JOIN web_bundle_upload_contents c ON c.upload_id = u.id
		   WHERE u.expires_at > $2
		 )
		 SELECT o.project_id, o.sha256, o.size, COALESCE(u.app_id, ''), COALESCE(MAX(u.kept), 0)
		 FROM web_bundle_objects o LEFT JOIN uses u ON u.project_id = o.project_id AND u.sha256 = o.sha256
		 GROUP BY o.project_id, o.sha256, o.size, u.app_id
		 ORDER BY o.project_id, o.sha256, u.app_id`, keep, now.Unix())
	if err != nil {
		return fmt.Errorf("list uses of web bundle objects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u domain.WebBundleObjectUse
		var kept int
		if err := rows.Scan(&u.ProjectID, &u.SHA256, &u.Size, &u.AppID, &kept); err != nil {
			return fmt.Errorf("scan use of web bundle object: %w", err)
		}
		u.Kept = kept > 0
		if err := fn(u); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Store methods.

func (s *Store) LFSUsage(ctx context.Context) (map[int64]int64, error) {
	return lfsUsage(ctx, s.q())
}

func (s *Store) EachWebBundleObjectUse(ctx context.Context, keep int, now time.Time, fn func(domain.WebBundleObjectUse) error) error {
	return eachWebBundleObjectUse(ctx, s.q(), keep, now, fn)
}

// txStore methods.

func (ts *txStore) LFSUsage(ctx context.Context) (map[int64]int64, error) {
	return lfsUsage(ctx, ts.q())
}

func (ts *txStore) EachWebBundleObjectUse(ctx context.Context, keep int, now time.Time, fn func(domain.WebBundleObjectUse) error) error {
	return eachWebBundleObjectUse(ctx, ts.q(), keep, now, fn)
}
