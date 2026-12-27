package domain

import (
	"io"
	"io/fs"
	"time"
)

// WebBundleFiles is the port for the files of web bundles. Stored files are named
// by project and SHA-256. The promoted folder, which is what gets backed up,
// shares the files of promoted builds with them and has the manifests too.
type WebBundleFiles interface {
	// CreateTemp returns a new file to receive an upload.
	CreateTemp(prefix string) (WebBundleTemp, error)
	// RemoveTemp removes the file with this name, if it is still there.
	RemoveTemp(name string) error
	// RemoveTempsBefore removes what was last written before t.
	RemoveTempsBefore(t time.Time) error

	// Store makes a closed temporary file the stored one, safe from a crash.
	Store(tempName, projectID, sha string) error
	// Open and Stat return fs.ErrNotExist if there is no such file.
	Open(projectID, sha string) (WebBundleFile, error)
	Stat(projectID, sha string) (fs.FileInfo, error)
	// Remove removes a stored file, if it is there.
	Remove(projectID, sha string) error

	// PromotedDir is where the promoted folder is, for people.
	PromotedDir() string
	OpenPromoted(projectID, sha string) (WebBundleFile, error)
	// Promote puts a stored file in the promoted folder too, and Restore does
	// the opposite. Both replace any other file there.
	Promote(projectID, sha string) error
	Restore(projectID, sha string) error
	// PromoteManifest writes a manifest to the promoted folder.
	PromoteManifest(projectID, digest, manifest string) error
	// PrunePromoted removes all from the promoted folder but these files and
	// manifests.
	PrunePromoted(files, manifests map[WebBundleFileKey]bool) error
}

// WebBundleFileKey names a stored file by its SHA-256, or a manifest by its digest.
type WebBundleFileKey struct{ ProjectID, Hash string }

// WebBundleFile is an open file of WebBundleFiles.
type WebBundleFile interface {
	fs.File
	io.Seeker
	Name() string
}

// WebBundleTemp is a file that receives an upload.
type WebBundleTemp interface {
	io.WriteCloser
	Name() string
	// Sync returns once the content is on disk.
	Sync() error
}
