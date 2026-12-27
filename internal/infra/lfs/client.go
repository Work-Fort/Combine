package lfs

import (
	"context"
	"io"
	"net/http"

	"github.com/Work-Fort/Combine/internal/domain"
)

// DownloadCallback gets called for every requested LFS object to process its content
type DownloadCallback = domain.LFSDownload

// UploadCallback gets called for every requested LFS object to provide its content
type UploadCallback func(p Pointer, objectError error) (io.ReadCloser, error)

// Client is a Git LFS client to communicate with a LFS source API.
type Client interface {
	Download(ctx context.Context, objects []Pointer, callback DownloadCallback) error
	Upload(ctx context.Context, objects []Pointer, callback UploadCallback) error
}

// NewClient returns a new Git LFS client that sends its requests with t.
func NewClient(e Endpoint, t http.RoundTripper) Client {
	if e.Scheme == "http" || e.Scheme == "https" {
		return newHTTPClient(e, &http.Client{Transport: t})
	}
	// TODO: support ssh client
	return nil
}
