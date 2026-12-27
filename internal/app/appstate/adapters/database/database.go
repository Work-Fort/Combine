// Package database keeps the tables of the app state module, on PostgreSQL or
// SQLite.
package database

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Combine/internal/app/appstate"

	// Database drivers.
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// versionTable keeps the module's migrations apart from Combine's.
const versionTable = "app_state_schema_version"

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Store implements appstate.Store with connections of its own.
type Store struct {
	reader
	db *sql.DB
}

var _ appstate.Store = (*Store)(nil)

// Open connects to a postgres:// URL or an SQLite DSN, and migrates the module's
// tables.
func Open(ctx context.Context, dsn string) (_ *Store, err error) {
	s := &Store{}
	s.postgres = strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")
	if s.postgres {
		s.db, err = sql.Open("pgx", dsn)
	} else {
		s.db, err = sql.Open("sqlite", sqliteDSN(dsn))
	}
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	defer func() {
		if err != nil {
			_ = s.db.Close()
		}
	}()
	s.q = s.db
	s.db.SetMaxOpenConns(10)
	if !s.postgres {
		s.db.SetMaxOpenConns(1)
	}

	provider, err := migrations(s)
	if err != nil {
		return nil, fmt.Errorf("load migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func migrations(s *Store) (*goose.Provider, error) {
	dialect := goose.DialectSQLite3
	if s.postgres {
		dialect = goose.DialectPostgres
	}
	files, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(dialect, s.db, files,
		goose.WithTableName(versionTable), goose.WithDisableGlobalRegistry(true))
}

// sqliteDSN makes every connection wait for the locks of Combine's own
// connections to the same file.
func sqliteDSN(dsn string) string {
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
}

// Close closes the connections.
func (s *Store) Close() error { return s.db.Close() }

// bind numbers the ? placeholders of a query for PostgreSQL. Queries here have
// no other question marks.
func (r reader) bind(query string) string {
	if !r.postgres {
		return query
	}
	var b strings.Builder
	for i, part := range strings.Split(query, "?") {
		if i > 0 {
			b.WriteString("$" + strconv.Itoa(i))
		}
		b.WriteString(part)
	}
	return b.String()
}

// slotColumns are what scan reads. A conflict is a snapshot without a revision.
const slotColumns = `id, user_id, project_id, app_id, bundle_digest, label, current_revision, created_at, updated_at,
	origin_slot_id, origin_digest, shared_by_id, shared_by_name,
	(SELECT COUNT(*) FROM app_state_snapshots c WHERE c.slot_id = app_state_slots.id AND c.revision = 0)`

func scanSlot(s *appstate.Slot, row interface{ Scan(...any) error }) error {
	return row.Scan(&s.ID, &s.UserID, &s.ProjectID, &s.AppID, &s.Digest, &s.Label, &s.Revision, &s.CreatedAt, &s.UpdatedAt,
		&s.OriginSlotID, &s.OriginDigest, &s.SharedByID, &s.SharedByName, &s.Conflicts)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// InsertSlot saves a new slot.
func (s *Store) InsertSlot(ctx context.Context, sl appstate.Slot) error {
	return s.insertSlot(ctx, s.db, sl)
}

func (r reader) insertSlot(ctx context.Context, db execer, sl appstate.Slot) error {
	_, err := db.ExecContext(ctx, r.bind(`INSERT INTO app_state_slots
		(id, user_id, project_id, app_id, bundle_digest, label, current_revision, created_at, updated_at, label_fold,
		origin_slot_id, origin_digest, shared_by_id, shared_by_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		sl.ID, sl.UserID, sl.ProjectID, sl.AppID, sl.Digest, sl.Label, sl.Revision, sl.CreatedAt, sl.UpdatedAt, strings.ToLower(sl.Label),
		sl.OriginSlotID, sl.OriginDigest, sl.SharedByID, sl.SharedByName)
	if err != nil {
		return fmt.Errorf("insert slot: %w", err)
	}
	return nil
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// ListSlots returns the last updated slots first.
func (s *Store) ListSlots(ctx context.Context, f appstate.SlotFilter) ([]appstate.Slot, error) {
	query, args := `SELECT `+slotColumns+` FROM app_state_slots WHERE user_id = ?`, []any{f.UserID}
	for _, c := range []struct{ column, value string }{
		{"project_id", f.ProjectID}, {"app_id", f.AppID}, {"bundle_digest", f.Digest},
	} {
		if c.value != "" {
			query += ` AND ` + c.column + ` = ?`
			args = append(args, c.value)
		}
	}
	if f.LabelQuery != "" {
		query += ` AND label_fold LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeEscaper.Replace(f.LabelQuery)+"%")
	}
	if f.Conflicts {
		query += ` AND EXISTS (SELECT 1 FROM app_state_snapshots c WHERE c.slot_id = app_state_slots.id AND c.revision = 0)`
	}
	if f.After != nil {
		query += ` AND (updated_at, id) < (?, ?)`
		args = append(args, f.After.At, f.After.ID)
	}
	query += ` ORDER BY updated_at DESC, id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, s.bind(query), append(args, f.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("list slots: %w", err)
	}
	defer rows.Close()
	var out []appstate.Slot
	for rows.Next() {
		var sl appstate.Slot
		if err := scanSlot(&sl, rows); err != nil {
			return nil, fmt.Errorf("list slots: %w", err)
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

// RenameSlot returns ErrNotFound for a slot of someone else.
func (s *Store) RenameSlot(ctx context.Context, userID, slotID, label string, now int64) (*appstate.Slot, error) {
	var sl appstate.Slot
	err := scanSlot(&sl, s.db.QueryRowContext(ctx, s.bind(`UPDATE app_state_slots SET label = ?, label_fold = ?, updated_at = ?
		WHERE id = ? AND user_id = ? RETURNING `+slotColumns),
		label, strings.ToLower(label), now, slotID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, appstate.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("rename slot: %w", err)
	}
	return &sl, nil
}
