package lfs

import (
	"context"
	"io"

	"github.com/Work-Fort/Combine/internal/domain/lfs"
)

// TransferAdapter represents an adapter for downloading/uploading LFS objects
type TransferAdapter interface {
	Name() string
	Download(ctx context.Context, p lfs.Pointer, l *lfs.Link) (io.ReadCloser, error)
	Upload(ctx context.Context, p lfs.Pointer, r io.Reader, l *lfs.Link) error
	Verify(ctx context.Context, p lfs.Pointer, l *lfs.Link) error
}
