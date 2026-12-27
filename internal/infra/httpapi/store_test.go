package web

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// migrated returns an empty database with all migrations. They take long with the
// race detector, so they run once and every store starts from a copy.
var migrated = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "combine-store")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	path := filepath.Join(dir, "combine.db")
	st, err := sqlite.Open(path)
	if err != nil {
		return nil, err
	}
	// The last connection writes the log back into the file.
	if err := st.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// openTestStore opens a new store.
func openTestStore(t *testing.T) domain.Store {
	t.Helper()
	return openFileStore(t, t.TempDir())
}

// openFileStore opens the store in dir, which is new if there is none.
func openFileStore(t *testing.T, dir string) domain.Store {
	t.Helper()
	path := filepath.Join(dir, "combine.db")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		empty, err := migrated()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, empty, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Nothing here has to survive a power cut.
	st, err := sqlite.Open(path + "?_pragma=synchronous(off)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}
