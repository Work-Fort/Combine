package domain

import "context"

// PermissionBundles is the port to the service that defines permission bundles.
type PermissionBundles interface {
	// FetchBundles returns the document with the bundles and their assignments.
	FetchBundles(ctx context.Context) ([]byte, error)
}
