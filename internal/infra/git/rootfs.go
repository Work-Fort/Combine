package git

import (
	"io/fs"
	"os"
)

// rootFS is the directory of this name as a file system. Unlike os.DirFS, it refuses
// symbolic links that lead out of the directory. It holds nothing open between calls.
type rootFS string

var _ fs.StatFS = rootFS("")

// Open implements fs.FS.
func (d rootFS) Open(name string) (fs.File, error) {
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck // the file stays open without it
	return root.FS().Open(name)
}

// Stat implements fs.StatFS.
func (d rootFS) Stat(name string) (fs.FileInfo, error) {
	root, err := os.OpenRoot(string(d))
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck
	return fs.Stat(root.FS(), name)
}
