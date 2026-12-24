package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const webBundleVisibilityColumns = `project_id, app_id, channel, revision, visibility, changed_by, changed_by_name, changed_at, kind`

func getWebBundleVisibility(ctx context.Context, q querier, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	var v domain.WebBundleVisibility
	var at int64
	err := q.QueryRowContext(ctx,
		`SELECT `+webBundleVisibilityColumns+` FROM web_bundle_visibility
		 WHERE project_id = $1 AND app_id = $2 AND channel = $3 ORDER BY revision DESC LIMIT 1`,
		c.ProjectID, c.AppID, c.Channel).
		Scan(&v.ProjectID, &v.AppID, &v.Channel, &v.Revision, &v.Visibility, &v.ChangedBy, &v.ChangedByName, &at, &v.Kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get web bundle visibility: %w", err)
	}
	v.ChangedAt = time.Unix(at, 0).UTC()
	return &v, nil
}

func createWebBundleVisibility(ctx context.Context, q querier, v *domain.WebBundleVisibility) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO web_bundle_visibility (`+webBundleVisibilityColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		v.ProjectID, v.AppID, v.Channel, v.Revision, v.Visibility, v.ChangedBy, v.ChangedByName, v.ChangedAt.Unix(), v.Kind)
	if isUniqueViolation(err) {
		return domain.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("insert web bundle visibility: %w", err)
	}
	return nil
}

func isWebBundleOpen(ctx context.Context, q querier, projectID, appID, digest string) (bool, error) {
	var open bool
	if err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM web_bundle_promotions p
		   WHERE p.project_id = $1 AND p.app_id = $2 AND p.digest = $3
		   AND (SELECT v.visibility FROM web_bundle_visibility v
		     WHERE v.project_id = p.project_id AND v.app_id = p.app_id AND v.channel = p.channel
		     ORDER BY v.revision DESC LIMIT 1) = $4)`,
		projectID, appID, digest, domain.VisibilitySignedIn).Scan(&open); err != nil {
		return false, fmt.Errorf("find open channel of web bundle: %w", err)
	}
	return open, nil
}

// Store methods.

func (s *Store) GetWebBundleVisibility(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	return getWebBundleVisibility(ctx, s.q(), c)
}

func (s *Store) CreateWebBundleVisibility(ctx context.Context, v *domain.WebBundleVisibility) error {
	return createWebBundleVisibility(ctx, s.q(), v)
}

func (s *Store) IsWebBundleOpen(ctx context.Context, projectID, appID, digest string) (bool, error) {
	return isWebBundleOpen(ctx, s.q(), projectID, appID, digest)
}

// txStore methods.

func (ts *txStore) GetWebBundleVisibility(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error) {
	return getWebBundleVisibility(ctx, ts.q(), c)
}

func (ts *txStore) CreateWebBundleVisibility(ctx context.Context, v *domain.WebBundleVisibility) error {
	return createWebBundleVisibility(ctx, ts.q(), v)
}

func (ts *txStore) IsWebBundleOpen(ctx context.Context, projectID, appID, digest string) (bool, error) {
	return isWebBundleOpen(ctx, ts.q(), projectID, appID, digest)
}
