// Package credfile keeps the key and the freshness mark of the forge credentials
// in files.
package credfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Files are the places of both files. They must be outside DataPath.
type Files struct {
	KeyFile, MarkFile string
	DataPath          string
}

// Configured implements domain.CredentialFiles.
func (f Files) Configured() bool { return f.KeyFile != "" && f.MarkFile != "" }

// InDataDir implements domain.CredentialFiles.
func (f Files) InDataDir() bool {
	return inside(f.KeyFile, f.DataPath) || inside(f.MarkFile, f.DataPath)
}

// OpenMark implements domain.CredentialFiles.
func (f Files) OpenMark() (domain.CredentialMark, error) {
	m, err := openMark(f.MarkFile)
	if err != nil {
		return nil, pathless(err) // not a nil *Mark in the interface
	}
	return m, nil
}

// ReadKeys implements domain.CredentialKeyFile.
func (f Files) ReadKeys() ([]byte, error) {
	data, err := os.ReadFile(f.KeyFile)
	return data, pathless(err)
}

// CreateKeys implements domain.CredentialKeyFile.
func (f Files) CreateKeys(content []byte) (err error) {
	defer func() { err = pathless(err) }()
	file, err := os.OpenFile(f.KeyFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(f.KeyFile))
	}
	return syncDir(filepath.Dir(f.KeyFile))
}

// pathless drops file names from an error, because the health report is public.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError // of a rename, with both names
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}

// inside reports whether path is in dir, with links resolved as far as they exist.
func inside(path, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(resolve(dir), resolve(path))
	return err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func resolve(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if parent := filepath.Dir(path); parent != path {
		return filepath.Join(resolve(parent), filepath.Base(path))
	}
	return path
}
