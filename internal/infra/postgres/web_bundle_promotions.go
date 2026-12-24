package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func hasWebBundleReceipt(ctx context.Context, q querier, projectID, appID, sourceSHA, digest string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM web_bundle_receipts WHERE project_id = $1 AND game_id = $2 AND source_sha = $3 AND digest = $4`,
		projectID, appID, sourceSHA, digest).Scan(&n); err != nil {
		return false, fmt.Errorf("find web bundle receipt: %w", err)
	}
	return n > 0, nil
}

const webBundlePromotionColumns = `project_id, app_id, channel, revision, source_sha, digest, promoted_by, promoted_at`

func getWebBundlePromotion(ctx context.Context, q querier, c domain.WebBundleChannel) (*domain.WebBundlePromotion, error) {
	var p domain.WebBundlePromotion
	var at int64
	err := q.QueryRowContext(ctx,
		`SELECT `+webBundlePromotionColumns+` FROM web_bundle_promotions
		 WHERE project_id = $1 AND app_id = $2 AND channel = $3 ORDER BY revision DESC LIMIT 1`,
		c.ProjectID, c.AppID, c.Channel).
		Scan(&p.ProjectID, &p.AppID, &p.Channel, &p.Revision, &p.SourceSHA, &p.Digest, &p.PromotedBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get web bundle promotion: %w", err)
	}
	p.PromotedAt = time.Unix(at, 0).UTC()
	return &p, nil
}

func listLiveWebBundles(ctx context.Context, q querier, projectID, appID string) ([]domain.WebBundlePromotion, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+webBundlePromotionColumns+` FROM web_bundle_promotions p
		 WHERE p.project_id = $1 AND p.app_id = $2 AND p.revision = (SELECT MAX(m.revision) FROM web_bundle_promotions m
		   WHERE m.project_id = p.project_id AND m.app_id = p.app_id AND m.channel = p.channel)
		 ORDER BY p.channel`, projectID, appID)
	if err != nil {
		return nil, fmt.Errorf("list live web bundles: %w", err)
	}
	defer rows.Close()
	var live []domain.WebBundlePromotion
	for rows.Next() {
		var p domain.WebBundlePromotion
		var at int64
		if err := rows.Scan(&p.ProjectID, &p.AppID, &p.Channel, &p.Revision, &p.SourceSHA, &p.Digest, &p.PromotedBy, &at); err != nil {
			return nil, fmt.Errorf("scan live web bundle: %w", err)
		}
		p.PromotedAt = time.Unix(at, 0).UTC()
		live = append(live, p)
	}
	return live, rows.Err()
}

func listLiveWebBundlesOfAll(ctx context.Context, q querier, channel string) ([]domain.LiveWebBundle, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT p.project_id, p.app_id, p.channel, p.revision, p.source_sha, p.digest, p.promoted_by, p.promoted_at,
		   (b.manifest::json -> 'launch')::text,
		   COALESCE((SELECT v.visibility FROM web_bundle_visibility v
		     WHERE v.project_id = p.project_id AND v.app_id = p.app_id AND v.channel = p.channel
		     ORDER BY v.revision DESC LIMIT 1), ''),
		   COALESCE((SELECT v.kind FROM web_bundle_visibility v
		     WHERE v.project_id = p.project_id AND v.app_id = p.app_id AND v.channel = p.channel
		     ORDER BY v.revision DESC LIMIT 1), '')
		 FROM web_bundle_promotions p
		 JOIN web_bundles b ON b.project_id = p.project_id AND b.digest = p.digest
		 WHERE p.revision = (SELECT MAX(m.revision) FROM web_bundle_promotions m
		   WHERE m.project_id = p.project_id AND m.app_id = p.app_id AND m.channel = p.channel)
		 AND ($1 = '' OR p.channel = $1)`, channel)
	if err != nil {
		return nil, fmt.Errorf("list live web bundles of all apps: %w", err)
	}
	defer rows.Close()
	var live []domain.LiveWebBundle
	for rows.Next() {
		var b domain.LiveWebBundle
		var at int64
		if err := rows.Scan(&b.ProjectID, &b.AppID, &b.Channel, &b.Revision, &b.SourceSHA, &b.Digest, &b.PromotedBy, &at,
			&b.Launch, &b.Visibility, &b.Kind); err != nil {
			return nil, fmt.Errorf("scan live web bundle: %w", err)
		}
		b.PromotedAt = time.Unix(at, 0).UTC()
		live = append(live, b)
	}
	return live, rows.Err()
}

func createWebBundlePromotion(ctx context.Context, q querier, p *domain.WebBundlePromotion) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO web_bundle_promotions (`+webBundlePromotionColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		p.ProjectID, p.AppID, p.Channel, p.Revision, p.SourceSHA, p.Digest, p.PromotedBy, p.PromotedAt.Unix())
	if isUniqueViolation(err) {
		return domain.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("insert web bundle promotion: %w", err)
	}
	return nil
}

func listPromotedWebBundles(ctx context.Context, q querier) ([]domain.WebBundle, error) {
	rows, err := q.QueryContext(ctx,
		`WITH live AS (
		   SELECT p.project_id, p.app_id, p.channel, p.digest FROM web_bundle_promotions p
		   WHERE p.revision = (SELECT MAX(m.revision) FROM web_bundle_promotions m
		     WHERE m.project_id = p.project_id AND m.app_id = p.app_id AND m.channel = p.channel)
		 ), prior AS (
		   SELECT p.project_id, p.digest FROM web_bundle_promotions p
		   JOIN live l ON l.project_id = p.project_id AND l.app_id = p.app_id AND l.channel = p.channel
		   WHERE p.revision = (SELECT MAX(m.revision) FROM web_bundle_promotions m
		     WHERE m.project_id = p.project_id AND m.app_id = p.app_id AND m.channel = p.channel AND m.digest <> l.digest)
		 )
		 SELECT b.project_id, b.digest, b.manifest, b.created_at FROM web_bundles b
		 JOIN (SELECT project_id, digest FROM live UNION SELECT project_id, digest FROM prior) k
		   ON k.project_id = b.project_id AND k.digest = b.digest
		 ORDER BY b.project_id, b.digest`)
	if err != nil {
		return nil, fmt.Errorf("list promoted web bundles: %w", err)
	}
	defer rows.Close()
	var bundles []domain.WebBundle
	for rows.Next() {
		var b domain.WebBundle
		var created int64
		if err := rows.Scan(&b.ProjectID, &b.Digest, &b.Manifest, &created); err != nil {
			return nil, fmt.Errorf("scan promoted web bundle: %w", err)
		}
		b.CreatedAt = time.Unix(created, 0).UTC()
		bundles = append(bundles, b)
	}
	return bundles, rows.Err()
}

// Store methods.

func (s *Store) HasWebBundleReceipt(ctx context.Context, projectID, appID, sourceSHA, digest string) (bool, error) {
	return hasWebBundleReceipt(ctx, s.q(), projectID, appID, sourceSHA, digest)
}

func (s *Store) GetWebBundlePromotion(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundlePromotion, error) {
	return getWebBundlePromotion(ctx, s.q(), c)
}

func (s *Store) ListLiveWebBundles(ctx context.Context, projectID, appID string) ([]domain.WebBundlePromotion, error) {
	return listLiveWebBundles(ctx, s.q(), projectID, appID)
}

func (s *Store) ListLiveWebBundlesOfAll(ctx context.Context, channel string) ([]domain.LiveWebBundle, error) {
	return listLiveWebBundlesOfAll(ctx, s.q(), channel)
}

func (s *Store) CreateWebBundlePromotion(ctx context.Context, p *domain.WebBundlePromotion) error {
	return createWebBundlePromotion(ctx, s.q(), p)
}

func (s *Store) ListPromotedWebBundles(ctx context.Context) ([]domain.WebBundle, error) {
	return listPromotedWebBundles(ctx, s.q())
}

// txStore methods.

func (ts *txStore) HasWebBundleReceipt(ctx context.Context, projectID, appID, sourceSHA, digest string) (bool, error) {
	return hasWebBundleReceipt(ctx, ts.q(), projectID, appID, sourceSHA, digest)
}

func (ts *txStore) GetWebBundlePromotion(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundlePromotion, error) {
	return getWebBundlePromotion(ctx, ts.q(), c)
}

func (ts *txStore) ListLiveWebBundles(ctx context.Context, projectID, appID string) ([]domain.WebBundlePromotion, error) {
	return listLiveWebBundles(ctx, ts.q(), projectID, appID)
}

func (ts *txStore) ListLiveWebBundlesOfAll(ctx context.Context, channel string) ([]domain.LiveWebBundle, error) {
	return listLiveWebBundlesOfAll(ctx, ts.q(), channel)
}

func (ts *txStore) CreateWebBundlePromotion(ctx context.Context, p *domain.WebBundlePromotion) error {
	return createWebBundlePromotion(ctx, ts.q(), p)
}

func (ts *txStore) ListPromotedWebBundles(ctx context.Context) ([]domain.WebBundle, error) {
	return listPromotedWebBundles(ctx, ts.q())
}
