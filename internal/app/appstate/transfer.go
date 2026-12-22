package appstate

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"charm.land/log/v2"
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
	"app_state_deletions",
}

const (
	archiveFormat = 1
	manifestName  = "manifest.json"
	endName       = "end.json"
	// chunkBytes is about how much of a table one entry of an archive has.
	chunkBytes = 4 << 20
	// maxEntryBytes limits an entry that has to fit in memory.
	maxEntryBytes = 64 << 20
)

// Offline is what the commands need that work on the module without a server.
type Offline struct {
	DSN, Dir string // as in Options
	Logger   *log.Logger
}

// manifest is the first entry of an archive.
type manifest struct {
	Format int `json:"format"`
	// SchemaVersion is that of the tables. An import needs the same one.
	SchemaVersion int64 `json:"schema_version"`
}

// Totals is the last entry of an archive. One without it was cut off.
type Totals struct {
	Rows  int   `json:"rows"`
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"` // of the files
	// Damaged names files of snapshots that were missing or damaged at the
	// export, as <hash of the user ID>/<SHA-256>.
	Damaged []string `json:"damaged,omitempty"`
}

// open returns a module that nothing else uses at the same time. All known
// deletions are applied.
func (o Offline) open(ctx context.Context) (*Module, error) {
	folder, err := lockFolder(o.Dir, syscall.LOCK_EX)
	if err != nil {
		return nil, fmt.Errorf("open the app state folder: %w", err)
	}
	m := &Module{
		storage: &storage{dir: o.Dir, recheck: storageRecheck, logger: o.Logger},
		logger:  o.Logger, now: time.Now, stop: func() {}, folder: folder,
	}
	if m.store, err = openStore(ctx, o.DSN); err != nil {
		return nil, errors.Join(err, folder.Close())
	}
	if err := m.prepare(ctx); err != nil {
		return nil, errors.Join(err, m.Close())
	}
	return m, nil
}

// Export writes the module's tables and files to w, as a tar archive. It fails if
// files of snapshots are missing or damaged, unless skipDamaged is set.
func (o Offline) Export(ctx context.Context, w io.Writer, skipDamaged bool) (total Totals, err error) {
	m, err := o.open(ctx)
	if err != nil {
		return total, err
	}
	defer func() { err = errors.Join(err, m.Close()) }()

	version, err := m.store.version(ctx)
	if err != nil {
		return total, err
	}
	out := tar.NewWriter(w)
	if err := writeJSON(out, manifestName, manifest{archiveFormat, version}); err != nil {
		return total, err
	}
	objects, err := m.store.objects(ctx)
	if err != nil {
		return total, err
	}
	// Files first, so that an import changes the database only at its end.
	for _, name := range sortedKeys(objects) {
		folder, sha, _ := strings.Cut(name, "/")
		size, err := exportFile(ctx, out, m.storage.objectIn(folder, sha), name)
		if errors.Is(err, errDamaged) {
			if objects[name] {
				total.Damaged = append(total.Damaged, name)
			}
			continue // Otherwise it belongs to a write that did not send it yet.
		}
		if err != nil {
			return total, fmt.Errorf("export a file: %w", err)
		}
		total.Files++
		total.Bytes += size
	}
	if n := len(total.Damaged); n > 0 && !skipDamaged {
		return total, fmt.Errorf("%d stored files are missing or damaged, such as %s", n, total.Damaged[0])
	}
	for _, table := range tables {
		n, err := m.store.exportTable(ctx, out, table)
		if err != nil {
			return total, fmt.Errorf("export %s: %w", table, err)
		}
		total.Rows += n
	}
	if err := writeJSON(out, endName, total); err != nil {
		return total, err
	}
	return total, out.Close()
}

var errDamaged = errors.New("the file is missing or damaged")

// exportFile checks a file before it adds it.
func exportFile(ctx context.Context, out *tar.Writer, path, name string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, errDamaged
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, f)
	if err != nil {
		return 0, err
	}
	if hex.EncodeToString(hash.Sum(nil)) != filepath.Base(path) {
		return 0, errDamaged
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	if err := writeHeader(out, "files/"+name, size); err != nil {
		return 0, err
	}
	_, err = io.Copy(out, f)
	return size, err
}

func writeHeader(out *tar.Writer, name string, size int64) error {
	return out.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: size, Mode: 0o600})
}

func writeEntry(out *tar.Writer, name string, content []byte) error {
	if err := writeHeader(out, name, int64(len(content))); err != nil {
		return err
	}
	_, err := out.Write(content)
	return err
}

func writeJSON(out *tar.Writer, name string, v any) error {
	content, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeEntry(out, name, content)
}

// exportTable writes a table as JSON lines, in entries of a limited size.
func (s *store) exportTable(ctx context.Context, out *tar.Writer, table string) (count int, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM `+table)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	var chunk bytes.Buffer
	flush := func() error {
		if chunk.Len() == 0 {
			return nil
		}
		defer chunk.Reset()
		return writeEntry(out, "tables/"+table+".jsonl", chunk.Bytes())
	}
	lines := json.NewEncoder(&chunk)
	for rows.Next() {
		values, into := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			return 0, err
		}
		row := make(map[string]any, len(columns))
		for i, c := range columns {
			switch values[i].(type) {
			case string, int64:
				row[c] = values[i]
			default:
				return 0, fmt.Errorf("column %s has a %T", c, values[i])
			}
		}
		if err := lines.Encode(row); err != nil {
			return 0, err
		}
		if count++; chunk.Len() >= chunkBytes {
			if err := flush(); err != nil {
				return 0, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return count, flush()
}

// Import adds an archive to a module without app state. Either all of it is
// there afterwards, or nothing. Slots that the module knows as deleted go again.
func (o Offline) Import(ctx context.Context, r io.Reader) (total Totals, err error) {
	m, err := o.open(ctx)
	if err != nil {
		return total, err
	}
	defer func() { err = errors.Join(err, m.Close()) }()
	if msg, err := m.storage.test(); msg != "" {
		return total, errors.Join(errors.New(msg), err)
	}
	for _, table := range tables {
		var n int
		if err := m.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			return total, err
		}
		if n > 0 && table != "app_state_deletions" {
			return total, errors.New("there is app state in the database already; an import needs a module without any")
		}
	}
	existing, err := m.storage.files()
	if err != nil {
		return total, err
	}
	if len(existing) > 0 {
		return total, fmt.Errorf("the app state folder has %d files that the database does not know; check that both belong together, then remove them with the cleanup command", len(existing))
	}

	files := make(map[string]int64)
	committed := false
	defer func() {
		if committed {
			return
		}
		for name := range files {
			folder, sha, _ := strings.Cut(name, "/")
			err = errors.Join(err, os.Remove(m.storage.objectIn(folder, sha)))
		}
	}()
	if total, err = m.importArchive(ctx, tar.NewReader(r), files); err != nil {
		return total, fmt.Errorf("nothing was imported: %w", err)
	}
	committed = true

	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	return total, m.syncRecords(ctx)
}

var fileEntry = regexp.MustCompile(`^files/([0-9a-f]{64}/[0-9a-f]{64})$`)

// importArchive adds the names and sizes of the files it stores to files, also
// if it fails.
func (m *Module) importArchive(ctx context.Context, in *tar.Reader, files map[string]int64) (total Totals, err error) {
	var first manifest
	if err := readJSON(in, manifestName, &first); err != nil {
		return total, err
	}
	version, err := m.store.version(ctx)
	if err != nil {
		return total, err
	}
	if first.Format != archiveFormat || first.SchemaVersion != version {
		return total, fmt.Errorf("the archive has format %d with tables of version %d, not %d and %d; export and import with the same version of Combine",
			first.Format, first.SchemaVersion, archiveFormat, version)
	}

	var sqlTx tx
	var bytes int64
	rows := 0
	columns := make(map[string][]string)
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			return total, errors.New("the archive is not complete")
		}
		if err != nil {
			return total, err
		}
		if match := fileEntry.FindStringSubmatch(h.Name); match != nil && sqlTx.Tx == nil {
			name := match[1]
			folder, sha, _ := strings.Cut(name, "/")
			if _, ok := files[name]; ok {
				return total, fmt.Errorf("%s is there twice", h.Name)
			}
			temp, err := m.storage.receive(sha, h.Size, in)
			if err != nil {
				return total, fmt.Errorf("%s: %w", h.Name, err)
			}
			if err := m.storage.keep(temp, m.storage.objectIn(folder, sha)); err != nil {
				return total, errors.Join(err, os.Remove(temp))
			}
			files[name] = h.Size
			bytes += h.Size
			continue
		}
		if sqlTx.Tx == nil {
			begun, err := m.store.db.BeginTx(ctx, nil)
			if err != nil {
				return total, fmt.Errorf("begin transaction: %w", err)
			}
			defer begun.Rollback() //nolint: errcheck // no effect after the commit
			sqlTx = tx{begun, m.store}
		}
		if h.Name == endName {
			if err := decodeJSON(in, h, &total); err != nil {
				return total, err
			}
			break
		}
		table := strings.TrimSuffix(strings.TrimPrefix(h.Name, "tables/"), ".jsonl")
		if h.Name != "tables/"+table+".jsonl" || !slices.Contains(tables, table) {
			return total, fmt.Errorf("the archive has an unexpected entry %q", h.Name)
		}
		if columns[table] == nil {
			if columns[table], err = sqlTx.columns(ctx, table); err != nil {
				return total, err
			}
		}
		n, err := sqlTx.importRows(ctx, table, columns[table], in)
		if err != nil {
			return total, fmt.Errorf("import %s: %w", table, err)
		}
		rows += n
	}
	if rows != total.Rows || len(files) != total.Files || bytes != total.Bytes {
		return total, errors.New("the archive does not have all that it should")
	}
	if err := sqlTx.checkFiles(ctx, files, total.Damaged); err != nil {
		return total, err
	}
	return total, sqlTx.Commit()
}

func readJSON(in *tar.Reader, name string, into any) error {
	h, err := in.Next()
	if err != nil || h.Name != name {
		return errors.Join(errors.New("this is not an archive of app state"), err)
	}
	return decodeJSON(in, h, into)
}

func decodeJSON(in io.Reader, h *tar.Header, into any) error {
	if h.Size > maxEntryBytes {
		return fmt.Errorf("%s is too large", h.Name)
	}
	if err := json.NewDecoder(in).Decode(into); err != nil {
		return fmt.Errorf("%s: %w", h.Name, err)
	}
	return nil
}

func (t tx) columns(ctx context.Context, table string) ([]string, error) {
	rows, err := t.QueryContext(ctx, `SELECT * FROM `+table+` WHERE 1 = 0`)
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

func (t tx) importRows(ctx context.Context, table string, columns []string, in io.Reader) (count int, err error) {
	insert, err := t.PrepareContext(ctx, t.s.bind(`INSERT INTO `+table+` (`+strings.Join(columns, `, `)+`)
		VALUES (?`+strings.Repeat(`, ?`, len(columns)-1)+`)`+onConflict(table)))
	if err != nil {
		return 0, err
	}
	defer insert.Close()
	lines := json.NewDecoder(in)
	lines.UseNumber()
	for {
		var row map[string]any
		if err := lines.Decode(&row); errors.Is(err, io.EOF) {
			return count, nil
		} else if err != nil {
			return count, err
		}
		if len(row) != len(columns) {
			return count, errors.New("a row has other columns than the table")
		}
		values := make([]any, len(columns))
		for i, c := range columns {
			switch v := row[c].(type) {
			case string:
				values[i] = v
			case json.Number:
				if values[i], err = v.Int64(); err != nil {
					return count, err
				}
			default:
				return count, fmt.Errorf("a row has no valid %s", c)
			}
		}
		if _, err := insert.ExecContext(ctx, values...); err != nil {
			return count, err
		}
		count++
	}
}

// onConflict lets the target know some of the deletions already.
func onConflict(table string) string {
	if table == "app_state_deletions" {
		return ` ON CONFLICT DO NOTHING`
	}
	return ""
}

// checkFiles makes sure that every file of a snapshot is there with its size, or
// was known to be damaged.
func (t tx) checkFiles(ctx context.Context, files map[string]int64, damaged []string) error {
	known := make(map[string]bool, len(damaged))
	for _, name := range damaged {
		known[name] = true
	}
	rows, err := t.QueryContext(ctx, `SELECT DISTINCT user_id, sha256, size FROM app_state_snapshot_files`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var userID, sha string
		var size int64
		if err := rows.Scan(&userID, &sha, &size); err != nil {
			return err
		}
		name := userFolder(userID) + "/" + sha
		if got, ok := files[name]; (!ok || got != size) && !known[name] {
			return fmt.Errorf("the archive lacks the file %s", name)
		}
	}
	return rows.Err()
}

// Cleanup finds files in the storage folder that the database does not know, as
// after restoring them from an older backup, and deletes them if remove is set.
// It returns their number and size.
func (o Offline) Cleanup(ctx context.Context, remove bool) (count int, size int64, err error) {
	m, err := o.open(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer func() { err = errors.Join(err, m.Close()) }()
	known, err := m.store.objects(ctx)
	if err != nil {
		return 0, 0, err
	}
	files, err := m.storage.files()
	if err != nil {
		return 0, 0, err
	}
	for name, bytes := range files {
		if _, ok := known[name]; ok {
			continue
		}
		if remove {
			folder, sha, _ := strings.Cut(name, "/")
			if err := os.Remove(m.storage.objectIn(folder, sha)); err != nil {
				return count, size, err
			}
		}
		count++
		size += bytes
	}
	return count, size, nil
}

// files returns the sizes of all stored contents, by <user folder>/<SHA-256>.
func (s *storage) files() (map[string]int64, error) {
	files := make(map[string]int64)
	root := filepath.Join(s.dir, objectsDir)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if path == root && errors.Is(err, fs.ErrNotExist) {
			return fs.SkipAll
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) != 3 || !isSHA256(parts[2]) || parts[1] != parts[2][:2] {
			return nil // not ours
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[parts[0]+"/"+parts[2]] = info.Size()
		return nil
	})
	return files, err
}

// objects returns all contents, by <user folder>/<SHA-256>, and whether a
// snapshot has them.
func (s *store) objects(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.user_id, o.sha256, EXISTS (SELECT 1 FROM app_state_snapshot_files f
		WHERE f.user_id = o.user_id AND f.sha256 = o.sha256) FROM app_state_objects o`)
	if err != nil {
		return nil, fmt.Errorf("list objects: %w", err)
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var userID, sha string
		var kept bool
		if err := rows.Scan(&userID, &sha, &kept); err != nil {
			return nil, fmt.Errorf("list objects: %w", err)
		}
		out[userFolder(userID)+"/"+sha] = kept
	}
	return out, rows.Err()
}

func (s *store) version(ctx context.Context) (int64, error) {
	provider, err := migrations(s)
	if err != nil {
		return 0, err
	}
	return provider.GetDBVersion(ctx)
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
