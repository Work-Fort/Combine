package harness

import (
	"database/sql"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Kill ends the daemon at once, as a crash or a power cut does. Start starts it again.
func (d *Daemon) Kill(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill daemon: %v", err)
	}
	_ = d.cmd.Wait()
}

// Start starts a daemon that Kill ended, on the same data and addresses.
func (d *Daemon) Start(t *testing.T) {
	t.Helper()
	d.cmd = newCommand(d.cmd.Path, d.cmd.Env, d.stderrFile)
	if err := d.cmd.Start(); err != nil {
		t.Fatalf("start daemon again: %v", err)
	}
	d.waitReady(t, http.StatusOK)
}

// HoldImportReceipts makes the daemon wait when it saves the receipt of a revision import,
// while it can still read its database. SQLite gives up after five seconds.
func (d *Daemon) HoldImportReceipts(t *testing.T) (release func()) {
	t.Helper()
	if d.dsn != "" {
		db, err := sql.Open("pgx", d.dsn)
		if err != nil {
			t.Fatal("open the daemon's database") // the error may have the password
		}
		tx, err := db.BeginTx(t.Context(), nil)
		if err == nil {
			_, err = tx.ExecContext(t.Context(), "LOCK TABLE revision_imports IN SHARE MODE")
		}
		if err != nil {
			t.Fatalf("lock revision_imports: %v", err)
		}
		return func() { _ = tx.Rollback(); _ = db.Close() }
	}
	// In WAL mode, a writer has a lock on byte 120 of the shared memory file
	// (https://sqlite.org/walformat.html#wal_locks).
	f, err := os.OpenFile(filepath.Join(d.DataDir, "combine.db-shm"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: io.SeekStart, Start: 120, Len: 1}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if err = syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lock); err == nil {
			return func() { _ = f.Close() }
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock the database: %v", err)
		}
	}
}
