package appstate

import (
	"context"
	"database/sql"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/pressly/goose/v3"

	// Database drivers.
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// versionTable keeps the module's migrations apart from Combine's.
const versionTable = "app_state_schema_version"

//go:embed migrations/*.sql
var migrationFiles embed.FS

type store struct {
	db       *sql.DB
	postgres bool
}

func openStore(ctx context.Context, dsn string) (_ *store, err error) {
	s := &store{postgres: strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")}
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

func migrations(s *store) (*goose.Provider, error) {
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

func (s *store) close() error { return s.db.Close() }

// bind numbers the ? placeholders of a query for PostgreSQL. Queries here have
// no other question marks.
func (s *store) bind(query string) string {
	if !s.postgres {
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

type slot struct {
	id, userID               string
	projectID, appID, digest string
	label                    string
	revision                 int64
	conflicts                int32
	createdAt, updatedAt     int64 // Unix microseconds

	// Of a copy; empty otherwise.
	originSlotID, originDigest string
	sharedByID, sharedByName   string
}

// slotColumns are what scan reads. A conflict is a snapshot without a revision.
const slotColumns = `id, user_id, project_id, app_id, bundle_digest, label, current_revision, created_at, updated_at,
	origin_slot_id, origin_digest, shared_by_id, shared_by_name,
	(SELECT COUNT(*) FROM app_state_snapshots c WHERE c.slot_id = app_state_slots.id AND c.revision = 0)`

func (s *slot) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&s.id, &s.userID, &s.projectID, &s.appID, &s.digest, &s.label, &s.revision, &s.createdAt, &s.updatedAt,
		&s.originSlotID, &s.originDigest, &s.sharedByID, &s.sharedByName, &s.conflicts)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *store) insertSlot(ctx context.Context, db execer, sl slot) error {
	_, err := db.ExecContext(ctx, s.bind(`INSERT INTO app_state_slots
		(id, user_id, project_id, app_id, bundle_digest, label, current_revision, created_at, updated_at, label_fold,
		origin_slot_id, origin_digest, shared_by_id, shared_by_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		sl.id, sl.userID, sl.projectID, sl.appID, sl.digest, sl.label, sl.revision, sl.createdAt, sl.updatedAt, strings.ToLower(sl.label),
		sl.originSlotID, sl.originDigest, sl.sharedByID, sl.sharedByName)
	if err != nil {
		return fmt.Errorf("insert slot: %w", err)
	}
	return nil
}

// slotFilter selects slots of one user. Empty fields match everything.
type slotFilter struct {
	userID                   string
	projectID, appID, digest string
	labelQuery               string // lower case
	conflicts                bool   // only slots with a conflict
	after                    *pagePosition
	limit                    int
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// listSlots returns the last updated slots first.
func (s *store) listSlots(ctx context.Context, f slotFilter) ([]slot, error) {
	query, args := `SELECT `+slotColumns+` FROM app_state_slots WHERE user_id = ?`, []any{f.userID}
	for _, c := range []struct{ column, value string }{
		{"project_id", f.projectID}, {"app_id", f.appID}, {"bundle_digest", f.digest},
	} {
		if c.value != "" {
			query += ` AND ` + c.column + ` = ?`
			args = append(args, c.value)
		}
	}
	if f.labelQuery != "" {
		query += ` AND label_fold LIKE ? ESCAPE '\'`
		args = append(args, "%"+likeEscaper.Replace(f.labelQuery)+"%")
	}
	if f.conflicts {
		query += ` AND EXISTS (SELECT 1 FROM app_state_snapshots c WHERE c.slot_id = app_state_slots.id AND c.revision = 0)`
	}
	if f.after != nil {
		query += ` AND (updated_at, id) < (?, ?)`
		args = append(args, f.after.updatedAt, f.after.id)
	}
	query += ` ORDER BY updated_at DESC, id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, s.bind(query), append(args, f.limit)...)
	if err != nil {
		return nil, fmt.Errorf("list slots: %w", err)
	}
	defer rows.Close()
	var out []slot
	for rows.Next() {
		var sl slot
		if err := sl.scan(rows); err != nil {
			return nil, fmt.Errorf("list slots: %w", err)
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

func (s *store) renameSlot(ctx context.Context, userID, slotID, label string, now int64) (*slot, error) {
	var sl slot
	err := sl.scan(s.db.QueryRowContext(ctx, s.bind(`UPDATE app_state_slots SET label = ?, label_fold = ?, updated_at = ?
		WHERE id = ? AND user_id = ? RETURNING `+slotColumns),
		label, strings.ToLower(label), now, slotID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("rename slot: %w", err)
	}
	return &sl, nil
}

// pagePosition is the last entry of a page.
type pagePosition struct {
	updatedAt int64 // or created, whichever the list is sorted by
	id        string
}

func (p pagePosition) token() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(p.updatedAt, 10) + " " + p.id))
}

// parsePageToken returns nil for the first page.
func parsePageToken(token string) (*pagePosition, error) {
	if token == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, err
	}
	at, id, ok := strings.Cut(string(raw), " ")
	if !ok || !plainText(id) {
		return nil, errors.New("malformed page token")
	}
	updatedAt, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return nil, err
	}
	return &pagePosition{updatedAt, id}, nil
}
