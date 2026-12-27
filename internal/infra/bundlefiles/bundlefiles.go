// Package bundlefiles keeps the files of web bundles in a folder.
package bundlefiles

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Dir is the domain.WebBundleFiles below one folder. The promoted folder is next
// to it. Its files are hard links, so it must be on the same volume. They are laid
// out like those of the main folder.
type Dir string

var _ domain.WebBundleFiles = Dir("")

// ObjectPath returns where a stored file is.
func (d Dir) ObjectPath(projectID, sha string) string {
	return filepath.Join(string(d), "objects", projectID, sha[:2], sha)
}

// IncompleteDir returns the folder of the temporary files.
func (d Dir) IncompleteDir() string { return filepath.Join(string(d), "incomplete") }

// PromotedDir implements domain.WebBundleFiles.
func (d Dir) PromotedDir() string { return string(d) + "-promoted" }

// PromotedObjectPath returns where a file is in the promoted folder.
func (d Dir) PromotedObjectPath(projectID, sha string) string {
	return filepath.Join(d.PromotedDir(), "objects", projectID, sha[:2], sha)
}

// PromotedIndexPath returns where a manifest is in the promoted folder.
func (d Dir) PromotedIndexPath(projectID, digest string) string {
	return filepath.Join(d.PromotedDir(), "index", projectID, digest+".json")
}

// CreateTemp implements domain.WebBundleFiles.
func (d Dir) CreateTemp(prefix string) (domain.WebBundleTemp, error) {
	if err := os.MkdirAll(d.IncompleteDir(), 0o750); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(d.IncompleteDir(), prefix+"-*")
	if err != nil {
		return nil, err
	}
	return f, nil
}

// RemoveTemp implements domain.WebBundleFiles.
func (Dir) RemoveTemp(name string) error { return remove(name) }

// RemoveTempsBefore implements domain.WebBundleFiles.
func (d Dir) RemoveTempsBefore(t time.Time) error {
	entries, err := os.ReadDir(d.IncompleteDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.ModTime().After(t) {
			continue
		}
		if err := remove(filepath.Join(d.IncompleteDir(), e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Store implements domain.WebBundleFiles.
func (d Dir) Store(tempName, projectID, sha string) error {
	object := d.ObjectPath(projectID, sha)
	if err := os.MkdirAll(filepath.Dir(object), 0o750); err != nil {
		return err
	}
	if err := os.Rename(tempName, object); err != nil {
		return err
	}
	return syncDir(filepath.Dir(object))
}

// Open implements domain.WebBundleFiles.
func (d Dir) Open(projectID, sha string) (domain.WebBundleFile, error) {
	return open(d.ObjectPath(projectID, sha))
}

// Stat implements domain.WebBundleFiles.
func (d Dir) Stat(projectID, sha string) (fs.FileInfo, error) {
	return os.Stat(d.ObjectPath(projectID, sha))
}

// Remove implements domain.WebBundleFiles.
func (d Dir) Remove(projectID, sha string) error { return remove(d.ObjectPath(projectID, sha)) }

// OpenPromoted implements domain.WebBundleFiles.
func (d Dir) OpenPromoted(projectID, sha string) (domain.WebBundleFile, error) {
	return open(d.PromotedObjectPath(projectID, sha))
}

// Promote implements domain.WebBundleFiles.
func (d Dir) Promote(projectID, sha string) error {
	return link(d.ObjectPath(projectID, sha), d.PromotedObjectPath(projectID, sha))
}

// Restore implements domain.WebBundleFiles.
func (d Dir) Restore(projectID, sha string) error {
	return link(d.PromotedObjectPath(projectID, sha), d.ObjectPath(projectID, sha))
}

// PromoteManifest implements domain.WebBundleFiles.
func (d Dir) PromoteManifest(projectID, digest, manifest string) error {
	path := d.PromotedIndexPath(projectID, digest)
	if got, err := os.ReadFile(path); err == nil && string(got) == manifest {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", []byte(manifest), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// PrunePromoted implements domain.WebBundleFiles.
func (d Dir) PrunePromoted(files, manifests map[domain.WebBundleFileKey]bool) error {
	keep := make(map[string]bool, len(files)+len(manifests))
	for k := range files {
		keep[d.PromotedObjectPath(k.ProjectID, k.Hash)] = true
	}
	for k := range manifests {
		keep[d.PromotedIndexPath(k.ProjectID, k.Hash)] = true
	}
	return filepath.WalkDir(d.PromotedDir(), func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || keep[path] {
			return err
		}
		return os.Remove(path)
	})
}

func open(path string) (domain.WebBundleFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// link makes newPath a hard link to oldPath, replacing any other file there.
func link(oldPath, newPath string) error {
	if err := os.MkdirAll(filepath.Dir(newPath), 0o750); err != nil {
		return err
	}
	err := os.Link(oldPath, newPath)
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	want, err := os.Stat(oldPath)
	if err != nil {
		return err
	}
	if got, err := os.Lstat(newPath); err == nil && os.SameFile(want, got) {
		return nil
	}
	temp := newPath + ".tmp"
	if err := os.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Link(oldPath, temp); err != nil {
		return err
	}
	return os.Rename(temp, newPath)
}
