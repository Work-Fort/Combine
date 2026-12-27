// Package seedfile reads the seed file that Pylon writes for a new local server.
package seedfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/Work-Fort/Combine/internal/domain"
)

const maxBytes = 1 << 20

// File is the domain.SeedFile at this path.
type File string

var _ domain.SeedFile = File("")

// Path implements domain.SeedFile.
func (f File) Path() string { return string(f) }

// Read implements domain.SeedFile.
func (f File) Read() ([]byte, error) {
	// O_NONBLOCK keeps a named pipe from blocking the start.
	file, err := os.OpenFile(string(f), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close() //nolint: errcheck

	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("mode is %04o, but the group and others must have no access", perm)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxBytes)
	}
	return data, nil
}
