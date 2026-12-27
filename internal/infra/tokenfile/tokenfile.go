// Package tokenfile reads the upstream tokens that the server was given.
package tokenfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Reader is the domain.UpstreamTokenReader for files and the environment.
type Reader struct{}

var _ domain.UpstreamTokenReader = Reader{}

// RealPath implements domain.UpstreamTokenReader.
func (r Reader) RealPath(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return real, err
	}
	if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	if parent, err = r.RealPath(parent); err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

// ReadToken implements domain.UpstreamTokenReader.
func (Reader) ReadToken(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}

// FallbackToken implements domain.UpstreamTokenReader.
func (Reader) FallbackToken() string { return os.Getenv("COMBINE_UPSTREAM_TOKEN") }
