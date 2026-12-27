package database

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// tables are all tables of the module, each after those it refers to.
var tables = []string{
	"app_state_slots",
	"app_state_objects",
	"app_state_snapshots",
	"app_state_snapshot_files",
	"app_state_writes",
	"app_state_write_files",
	"app_state_invitations",
	deletionsTable,
}

const deletionsTable = "app_state_deletions"

// Tables implements appstate.Archive.
func (s *Store) Tables() []string { return slices.Clone(tables) }

// Version returns that of the last migration.
func (s *Store) Version(ctx context.Context) (int64, error) {
	provider, err := migrations(s)
	if err != nil {
		return 0, err
	}
	return provider.GetDBVersion(ctx)
}

// Empty reports whether there is nothing but deletions.
func (s *Store) Empty(ctx context.Context) (bool, error) {
	for _, table := range tables {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			return false, err
		}
		if n > 0 && table != deletionsTable {
			return false, nil
		}
	}
	return true, nil
}

// Objects returns all contents, and whether a snapshot has them.
func (s *Store) Objects(ctx context.Context) ([]appstate.Object, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.user_id, o.sha256, EXISTS (SELECT 1 FROM app_state_snapshot_files f
		WHERE f.user_id = o.user_id AND f.sha256 = o.sha256) FROM app_state_objects o`)
	if err != nil {
		return nil, fmt.Errorf("list objects: %w", err)
	}
	defer rows.Close()
	var out []appstate.Object
	for rows.Next() {
		var o appstate.Object
		if err := rows.Scan(&o.UserID, &o.SHA256, &o.Kept); err != nil {
			return nil, fmt.Errorf("list objects: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// ExportRows calls fn with each row of a table.
func (s *Store) ExportRows(ctx context.Context, table string, fn func(row map[string]any) error) error {
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM `+table)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		values, into := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			return err
		}
		row := make(map[string]any, len(columns))
		for i, c := range columns {
			switch values[i].(type) {
			case string, int64:
				row[c] = values[i]
			default:
				return fmt.Errorf("column %s has a %T", c, values[i])
			}
		}
		if err := fn(row); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Import runs fn in a transaction.
func (s *Store) Import(ctx context.Context, fn func(tx appstate.ImportTx) error) error {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer sqlTx.Rollback() //nolint: errcheck // no effect after the commit
	if err := fn(tx{reader{sqlTx, s.postgres}, sqlTx}); err != nil {
		return err
	}
	return sqlTx.Commit()
}

func (t tx) columns(ctx context.Context, table string) ([]string, error) {
	rows, err := t.q.QueryContext(ctx, `SELECT * FROM `+table+` WHERE 1 = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	return columns, rows.Err()
}

// InsertRows adds rows until one comes with an error.
func (t tx) InsertRows(ctx context.Context, table string, rows iter.Seq2[map[string]any, error]) (count int, err error) {
	if !slices.Contains(tables, table) {
		return 0, fmt.Errorf("there is no table %q", table)
	}
	columns, err := t.columns(ctx, table)
	if err != nil {
		return 0, err
	}
	query := t.bind(`INSERT INTO ` + table + ` (` + strings.Join(columns, `, `) + `)
		VALUES (?` + strings.Repeat(`, ?`, len(columns)-1) + `)` + onConflict(table))
	insert, err := t.tx.PrepareContext(ctx, query) //nolint:sqlclosecheck // closed below; the check doesn't see it past the range over a function
	if err != nil {
		return 0, err
	}
	defer insert.Close()
	for row, err := range rows {
		if err != nil {
			return count, err
		}
		if len(row) != len(columns) {
			return count, errors.New("a row has other columns than the table")
		}
		values := make([]any, len(columns))
		for i, c := range columns {
			switch row[c].(type) {
			case string, int64:
				values[i] = row[c]
			default:
				return count, fmt.Errorf("a row has no valid %s", c)
			}
		}
		if _, err := insert.ExecContext(ctx, values...); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// onConflict lets the target know some of the deletions already.
func onConflict(table string) string {
	if table == deletionsTable {
		return ` ON CONFLICT DO NOTHING`
	}
	return ""
}

// SnapshotObjects returns the distinct contents of all snapshots.
func (t tx) SnapshotObjects(ctx context.Context) ([]appstate.ObjectSize, error) {
	rows, err := t.q.QueryContext(ctx, `SELECT DISTINCT user_id, sha256, size FROM app_state_snapshot_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []appstate.ObjectSize
	for rows.Next() {
		var o appstate.ObjectSize
		if err := rows.Scan(&o.UserID, &o.SHA256, &o.Size); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
