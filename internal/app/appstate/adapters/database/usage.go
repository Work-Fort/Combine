package database

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// EachObjectUse implements appstate.Store. It is one query, so that a content whose
// last snapshot goes meanwhile is not both used and unused. A write past its expiry
// is no longer open, though its row stays until the next cleanup.
func (s *Store) EachObjectUse(ctx context.Context, now int64, fn func(appstate.ObjectUse) error) error {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT o.user_id, o.sha256, COALESCE(u.project_id, ''), COALESCE(u.app_id, ''), COALESCE(u.size, 0)
		FROM app_state_objects o LEFT JOIN (
			SELECT f.user_id, f.sha256, sl.project_id, sl.app_id, MAX(f.size) AS size
			FROM app_state_snapshot_files f
			JOIN app_state_snapshots s ON s.id = f.snapshot_id
			JOIN app_state_slots sl ON sl.id = s.slot_id
			GROUP BY f.user_id, f.sha256, sl.project_id, sl.app_id
		) u ON u.user_id = o.user_id AND u.sha256 = o.sha256
		WHERE u.app_id IS NOT NULL OR NOT EXISTS (
			SELECT 1 FROM app_state_write_files f JOIN app_state_writes w ON w.id = f.write_id
			WHERE f.user_id = o.user_id AND f.sha256 = o.sha256 AND w.expires_at > ?)
		ORDER BY o.user_id, o.sha256`), now)
	if err != nil {
		return fmt.Errorf("list uses of objects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var u appstate.ObjectUse
		if err := rows.Scan(&u.UserID, &u.SHA256, &u.ProjectID, &u.AppID, &u.Size); err != nil {
			return fmt.Errorf("list uses of objects: %w", err)
		}
		if err := fn(u); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list uses of objects: %w", err)
	}
	return nil
}
