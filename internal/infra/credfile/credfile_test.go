package credfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Every error of the adapter goes to the public health report.
func TestErrorsNameNoFile(t *testing.T) {
	dir := t.TempDir()
	f := Files{KeyFile: filepath.Join(dir, "key"), MarkFile: filepath.Join(dir, "mark")}
	m, err := f.OpenMark()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	_, noKeys := f.ReadKeys()
	if !errors.Is(noKeys, fs.ErrNotExist) {
		t.Errorf("ReadKeys without a file = %v", noKeys)
	}
	if err := f.CreateKeys([]byte("a")); err != nil {
		t.Fatal(err)
	}
	keyExists := f.CreateKeys([]byte("b"))
	if data, err := f.ReadKeys(); err != nil || string(data) != "a" {
		t.Errorf("the key file was replaced: %q, %v", data, err)
	}
	// A folder in the place of the mark: the new file can be written, but not
	// renamed.
	if err := os.Mkdir(f.MarkFile, 0o700); err != nil {
		t.Fatal(err)
	}
	rename := m.Write(domain.CredentialMarkState{Generation: 1, Current: "x"})
	_, read := m.Read()
	_, open := Files{MarkFile: filepath.Join(dir, "none", "mark")}.OpenMark()
	if err := os.Remove(f.MarkFile + ".lock"); err != nil {
		t.Fatal(err)
	}
	lockGone := m.Write(domain.CredentialMarkState{})

	for name, err := range map[string]error{
		"no keys": noKeys, "key exists": keyExists, "rename": rename, "read": read, "open": open, "lock gone": lockGone,
	} {
		if err == nil || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "mark.") {
			t.Errorf("%s: error = %v, want one without a path", name, err)
		}
	}
}
