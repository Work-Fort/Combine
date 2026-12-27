package lfs

import (
	"fmt"
	"net/http"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Remote is the domain.LFSRemote for servers with the LFS HTTP API.
type Remote struct {
	// HTTPClient returns the client for requests with these network settings.
	HTTPClient func(net domain.UpstreamNetwork) (*http.Client, error)
}

var _ domain.LFSRemote = Remote{}

// Connect implements domain.LFSRemote.
func (r Remote) Connect(endpoint string, net domain.UpstreamNetwork) (domain.LFSClient, func(), error) {
	ep, err := NewEndpoint(endpoint)
	if err != nil {
		return nil, nil, fmt.Errorf("create LFS endpoint: %w", err)
	}
	hc, err := r.HTTPClient(net)
	if err != nil {
		return nil, nil, fmt.Errorf("create LFS client: %w", err)
	}
	client := NewClient(ep, hc.Transport)
	if client == nil {
		hc.CloseIdleConnections()
		return nil, nil, domain.ErrLFSEndpointUnsupported
	}
	return client, hc.CloseIdleConnections, nil
}
