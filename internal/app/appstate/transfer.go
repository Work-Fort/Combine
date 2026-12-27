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
	"iter"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"
)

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
	// OpenStore opens the tables, and migrates them. It is called once no server
	// uses the files.
	OpenStore func(ctx context.Context) (Store, error)
	Files     Files
	Logger    *log.Logger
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
	lock, err := o.Files.Lock(true)
	if err != nil {
		return nil, fmt.Errorf("open the app state folder: %w", err)
	}
	store, err := o.OpenStore(ctx)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	m := &Module{
		store: store, files: o.Files, lock: lock,
		logger: o.Logger, now: time.Now, stop: func() {},
	}
	if err := m.Prepare(ctx); err != nil {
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

	version, err := m.store.Version(ctx)
	if err != nil {
		return total, err
	}
	out := tar.NewWriter(w)
	if err := writeJSON(out, manifestName, manifest{archiveFormat, version}); err != nil {
		return total, err
	}
	objects, err := m.savedObjects(ctx)
	if err != nil {
		return total, err
	}
	// Files first, so that an import changes the database only at its end.
	for _, name := range slices.Sorted(maps.Keys(objects)) {
		size, err := m.exportFile(ctx, out, name)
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
	for _, table := range m.store.Tables() {
		n, err := m.exportTable(ctx, out, table)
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
func (m *Module) exportFile(ctx context.Context, out *tar.Writer, name string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f, err := m.files.Open(name)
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
	if hex.EncodeToString(hash.Sum(nil)) != path.Base(name) {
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

// savedObjects returns the names of all contents that the store knows, and whether a
// snapshot has them.
func (m *Module) savedObjects(ctx context.Context) (map[string]bool, error) {
	objects, err := m.store.Objects(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(objects))
	for _, o := range objects {
		out[ObjectName(o.UserID, o.SHA256)] = o.Kept
	}
	return out, nil
}

// exportTable writes a table as JSON lines, in entries of a limited size.
func (m *Module) exportTable(ctx context.Context, out *tar.Writer, table string) (count int, err error) {
	var chunk bytes.Buffer
	flush := func() error {
		if chunk.Len() == 0 {
			return nil
		}
		defer chunk.Reset()
		return writeEntry(out, "tables/"+table+".jsonl", chunk.Bytes())
	}
	lines := json.NewEncoder(&chunk)
	if err := m.store.ExportRows(ctx, table, func(row map[string]any) error {
		if err := lines.Encode(row); err != nil {
			return err
		}
		if count++; chunk.Len() >= chunkBytes {
			return flush()
		}
		return nil
	}); err != nil {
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
	if msg, err := m.files.Check(); msg != "" {
		return total, errors.Join(errors.New(msg), err)
	}
	empty, err := m.store.Empty(ctx)
	if err != nil {
		return total, err
	}
	if !empty {
		return total, errors.New("there is app state in the database already; an import needs a module without any")
	}
	existing, err := m.files.Objects()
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
		err = errors.Join(err, m.files.Remove(slices.Collect(maps.Keys(files))))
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
	version, err := m.store.Version(ctx)
	if err != nil {
		return total, err
	}
	if first.Format != archiveFormat || first.SchemaVersion != version {
		return total, fmt.Errorf("the archive has format %d with tables of version %d, not %d and %d; export and import with the same version of Combine",
			first.Format, first.SchemaVersion, archiveFormat, version)
	}

	h, size, err := m.importFiles(ctx, in, files)
	if err != nil {
		return total, err
	}
	// All of the tables in one transaction, which starts after the files.
	err = m.store.Import(ctx, func(tx ImportTx) error {
		rows := 0
		for h.Name != endName {
			table := strings.TrimSuffix(strings.TrimPrefix(h.Name, "tables/"), ".jsonl")
			if h.Name != "tables/"+table+".jsonl" || !slices.Contains(m.store.Tables(), table) {
				return fmt.Errorf("the archive has an unexpected entry %q", h.Name)
			}
			n, err := tx.InsertRows(ctx, table, readRows(in))
			if err != nil {
				return fmt.Errorf("import %s: %w", table, err)
			}
			rows += n
			if h, err = nextEntry(ctx, in); err != nil {
				return err
			}
		}
		if err := decodeJSON(in, h, &total); err != nil {
			return err
		}
		if rows != total.Rows || len(files) != total.Files || size != total.Bytes {
			return errors.New("the archive does not have all that it should")
		}
		return checkImported(ctx, tx, files, total.Damaged)
	})
	return total, err
}

// importFiles stores the files at the start of an archive. It returns the entry
// after them, and their size.
func (m *Module) importFiles(ctx context.Context, in *tar.Reader, files map[string]int64) (next *tar.Header, size int64, err error) {
	for {
		h, err := nextEntry(ctx, in)
		if err != nil {
			return nil, 0, err
		}
		match := fileEntry.FindStringSubmatch(h.Name)
		if match == nil {
			return h, size, nil
		}
		name := match[1]
		if _, ok := files[name]; ok {
			return nil, 0, fmt.Errorf("%s is there twice", h.Name)
		}
		sha := path.Base(name)
		temp, err := m.files.Receive(sha, checked(sha, h.Size, in))
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", h.Name, err)
		}
		if err := m.files.Keep(temp, name); err != nil {
			return nil, 0, errors.Join(err, m.files.Discard(temp))
		}
		files[name] = h.Size
		size += h.Size
	}
}

func nextEntry(ctx context.Context, in *tar.Reader) (*tar.Header, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h, err := in.Next()
	if errors.Is(err, io.EOF) {
		return nil, errors.New("the archive is not complete")
	}
	return h, err
}

// readRows reads the JSON lines of an entry.
func readRows(in io.Reader) iter.Seq2[map[string]any, error] {
	return func(yield func(map[string]any, error) bool) {
		lines := json.NewDecoder(in)
		lines.UseNumber()
		for {
			var row map[string]any
			err := lines.Decode(&row)
			if errors.Is(err, io.EOF) {
				return
			}
			for column, v := range row {
				if number, ok := v.(json.Number); ok && err == nil {
					row[column], err = number.Int64()
				}
			}
			if !yield(row, err) || err != nil {
				return
			}
		}
	}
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

// checkImported makes sure that every file of a snapshot is there with its size, or
// was known to be damaged.
func checkImported(ctx context.Context, tx ImportTx, files map[string]int64, damaged []string) error {
	known := make(map[string]bool, len(damaged))
	for _, name := range damaged {
		known[name] = true
	}
	objects, err := tx.SnapshotObjects(ctx)
	if err != nil {
		return err
	}
	for _, o := range objects {
		name := ObjectName(o.UserID, o.SHA256)
		if got, ok := files[name]; (!ok || got != o.Size) && !known[name] {
			return fmt.Errorf("the archive lacks the file %s", name)
		}
	}
	return nil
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
	known, err := m.savedObjects(ctx)
	if err != nil {
		return 0, 0, err
	}
	files, err := m.files.Objects()
	if err != nil {
		return 0, 0, err
	}
	var unknown []string
	for name, bytes := range files {
		if _, ok := known[name]; !ok {
			unknown = append(unknown, name)
			size += bytes
		}
	}
	if remove {
		if err := m.files.Remove(unknown); err != nil {
			return 0, 0, err
		}
	}
	return len(unknown), size, nil
}
