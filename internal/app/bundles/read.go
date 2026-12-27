package bundles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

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
	domain.WebBundleFile
	SHA256, MediaType string
}

// OpenFile opens the file of a build that its index lists under exactly path.
func (s *Service) OpenFile(ctx context.Context, projectID, appID, digest, path string) (*File, error) {
	m, err := s.Manifest(ctx, projectID, appID, digest)
	if err != nil {
		return nil, err
	}
	return s.openFile(projectID, m, path)
}

// OpenCover opens the cover that the launch metadata of a build names. It is
// ErrNotFound unless the content is a PNG, JPEG or WebP image of at most
// MaxCoverSize and the stored media type says so too: browsers load covers from
// Combine's own origin, so they must never get HTML or SVG.
func (s *Service) OpenCover(ctx context.Context, projectID, appID, digest string) (*File, error) {
	m, err := s.Manifest(ctx, projectID, appID, digest)
	if err != nil {
		return nil, err
	}
	// Without a cover the path is empty, which no index lists.
	f, err := s.openFile(projectID, m, m.GetLaunch().GetCover())
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	var mediaType string
	if err == nil {
		mediaType, err = coverType(f)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err == nil && (info.Size() > MaxCoverSize || mediaType == "" || mediaType != f.MediaType) {
		err = ErrNotFound
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// coverType returns the media type of an image that may be a cover, going by its
// content, or "" for anything else.
func coverType(r io.Reader) (string, error) {
	head, err := io.ReadAll(io.LimitReader(r, 512))
	if err != nil {
		return "", err
	}
	switch t := http.DetectContentType(head); t {
	case "image/png", "image/jpeg", "image/webp":
		return t, nil
	}
	return "", nil
}

// openFile opens the file that the index of m lists under exactly path.
func (s *Service) openFile(projectID string, m *combinev1.WebBundleManifest, path string) (*File, error) {
	for _, f := range m.GetFiles() {
		if f.GetPath() != path {
			continue
		}
		// path only selects an entry; the name on disk comes from the index.
		file, err := s.files.Open(projectID, f.GetSha256())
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
		return &File{WebBundleFile: file, SHA256: f.GetSha256(), MediaType: f.GetMediaType()}, nil
	}
	return nil, ErrNotFound
}
