package folder

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// recordsFile has a line with the time and ID of each deleted slot. It repeats
// the table of deletions, because a database that was restored from a backup does
// not know what was deleted since.
const recordsFile = "deletions"

// Records also returns the number of lines that are not valid, such as one
// that a crash cut off.
func (s *Folder) Records() (_ map[string]int64, damaged int, err error) {
	if info, err := os.Stat(s.dir); err != nil || !info.IsDir() {
		return nil, 0, errors.Join(errors.New("the app state folder is missing"), err)
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, recordsFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, 0, err
	}
	records := make(map[string]int64)
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		when, id, _ := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339Nano, when)
		if err != nil || !isSlotID(id) {
			damaged++
			continue
		}
		records[id] = at.UnixMicro()
	}
	return records, damaged, nil
}

// AppendRecords starts with a line break, in case the last line was cut off.
func (s *Folder) AppendRecords(records map[string]int64) error {
	if len(records) == 0 {
		return nil
	}
	var b bytes.Buffer
	b.WriteByte('\n')
	for id, at := range records {
		fmt.Fprintf(&b, "%s %s\n", time.UnixMicro(at).UTC().Format(time.RFC3339Nano), id)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, recordsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return syncDir(s.dir)
}

// isSlotID accepts what uuid.NewString makes. An ID that was cut off must not
// pass.
func isSlotID(s string) bool {
	return len(s) == 36 && strings.Trim(s, "0123456789abcdef-") == ""
}

// Lock keeps commands that need the folder for themselves apart from servers.
// Closing the file unlocks it.
func (s *Folder) Lock(exclusive bool) (io.Closer, error) {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	f, err := os.Open(s.dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err == nil {
		return f, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = appstate.ErrInUse
	} else if !exclusive {
		return f, nil // A filesystem without locks must not stop the server.
	}
	return nil, errors.Join(err, f.Close())
}
