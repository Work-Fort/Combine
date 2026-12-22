package bundles

import (
	"context"
	"errors"
	"fmt"
	"os"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ErrNotFound is the answer for an unknown build or file. Give it for a build
// that the user may not open too, so that nobody learns which builds exist.
var ErrNotFound error = &Error{Code: CodeNotFound, Message: "no such build or file, or no access to it"}

// Manifest returns the manifest of a build. There is none unless a receipt binds
// the project, the app and the digest.
func (s *Service) Manifest(ctx context.Context, projectID, appID, digest string) (*combinev1.WebBundleManifest, error) {
	b, err := s.store.GetWebBundleOfApp(ctx, projectID, appID, digest)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var m combinev1.WebBundleManifest
	if err := wire.Unmarshal([]byte(b.Manifest), &m); err != nil {
		return nil, fmt.Errorf("decode stored manifest: %w", err)
	}
	return &m, nil
}

// File is an open file of a build. Close it after use.
type File struct {
	*os.File
	SHA256, MediaType string
}

// OpenFile opens the file of a build that its index lists under exactly path.
func (s *Service) OpenFile(ctx context.Context, projectID, appID, digest, path string) (*File, error) {
	m, err := s.Manifest(ctx, projectID, appID, digest)
	if err != nil {
		return nil, err
	}
	for _, f := range m.GetFiles() {
		if f.GetPath() != path {
			continue
		}
		// path only selects an entry; the name on disk comes from the index.
		file, err := os.Open(s.objectPath(projectID, f.GetSha256()))
		if err != nil {
			return nil, fmt.Errorf("open a stored web bundle file: %w", err)
		}
		info, err := file.Stat()
		if err == nil && (!info.Mode().IsRegular() || info.Size() != f.GetSize()) {
			err = fmt.Errorf("stored web bundle file %s is damaged", f.GetSha256())
		}
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		return &File{File: file, SHA256: f.GetSha256(), MediaType: f.GetMediaType()}, nil
	}
	return nil, ErrNotFound
}
