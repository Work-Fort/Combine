package hive

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.PermissionBundles = (*Client)(nil)

// FetchBundles implements domain.PermissionBundles.
func (c *Client) FetchBundles(ctx context.Context) ([]byte, error) {
	return c.get(ctx, bundlesPath, "", "bundles")
}
