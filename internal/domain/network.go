package domain

import (
	"context"
	"time"
)

// NetworkSettings say how to reach upstreams. The proxy URLs may hold a user
// name and password, so never log or return them as they are.
type NetworkSettings struct {
	HTTPProxy  string
	HTTPSProxy string
	NoProxy    string
	// CABundle holds PEM certificates trusted in addition to the system's.
	CABundle string
}

// NetworkSettingsChange records who changed the network settings and when. It
// deliberately has no values.
type NetworkSettingsChange struct {
	ID        string
	Actor     SettingActor
	CreatedAt time.Time
}

// NetworkSettingsStore persists the network settings and their audit trail.
type NetworkSettingsStore interface {
	// GetNetworkSettings returns ErrNotFound if they were never saved.
	GetNetworkSettings(ctx context.Context) (*NetworkSettings, error)
	SaveNetworkSettings(ctx context.Context, n *NetworkSettings) error
	CreateNetworkSettingsChange(ctx context.Context, c *NetworkSettingsChange) error
	// ListNetworkSettingsChanges returns up to limit records, newest first.
	ListNetworkSettingsChanges(ctx context.Context, limit int) ([]*NetworkSettingsChange, error)
}
