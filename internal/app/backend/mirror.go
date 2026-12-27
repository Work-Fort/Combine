package backend

import (
	"context"

	"github.com/Work-Fort/Combine/internal/app/network"
)

// UpdateMirror fetches a pull mirror from its remote.
func (d *Backend) UpdateMirror(ctx context.Context, net *network.Snapshot, name string) error {
	return d.cfg.Ports.Remote.FetchMirror(ctx, net, name)
}
