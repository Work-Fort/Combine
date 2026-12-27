package backend

import (
	"context"

	"github.com/Work-Fort/Combine/internal/app/network"
)

// UpdateMirror fetches a pull mirror from its remote.
func (d *Backend) UpdateMirror(ctx context.Context, net *network.Snapshot, name string) error {
	return d.cfg.Ports.Remote.FetchMirror(ctx, net, name)
}

// FetchLFSObjects gets the LFS objects that a repository misses from endpoint.
func (d *Backend) FetchLFSObjects(ctx context.Context, net *network.Snapshot, name, endpoint string) error {
	client, done, err := d.cfg.Ports.LFSRemote.Connect(endpoint, net)
	if err != nil {
		return err
	}
	defer done()
	return d.StoreRepoMissingLFSObjects(ctx, name, client)
}
