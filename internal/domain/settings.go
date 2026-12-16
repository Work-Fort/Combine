package domain

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrInvalidSetting indicates a rejected server setting value.
var ErrInvalidSetting = errors.New("invalid setting")

// Keys in the settings table for background jobs and Git storage. They have no
// row until an administrator sets them.
const (
	SettingGitMaintenanceSchedule = "git_maintenance_schedule"
	SettingGitMaintenanceWorkers  = "git_maintenance_workers"
	SettingUpstreamSyncSchedule   = "upstream_sync_schedule"
	SettingMirrorPullSchedule     = "mirror_pull_schedule"
	SettingGitRefFormat           = "git_ref_format"
	SettingForgeDriftSchedule     = "forge_drift_schedule"
	// SettingForgePublishIdentity names the forge actors Combine publishes
	// as: comma-separated [owner=]type:id entries, e.g. app:123456.
	SettingForgePublishIdentity = "forge_publish_identity"
)

// SettingSource says where the value of a setting comes from.
type SettingSource string

// Setting sources, highest precedence first.
const (
	SettingFromDatabase    SettingSource = "database"
	SettingFromFlag        SettingSource = "flag"
	SettingFromEnvironment SettingSource = "environment"
	SettingFromConfigFile  SettingSource = "config_file"
	SettingFromDefault     SettingSource = "default"
)

// StaticSetting is a value given when the daemon started. It applies while the
// database has none.
type StaticSetting struct {
	Value  string
	Source SettingSource
	// Name is what the operator set, e.g. "--git-ref-format".
	Name string
}

// Keys in the settings table that control access. The rows only hold values
// from before the settings had flags; nothing but startup options sets them.
const (
	SettingAllowKeyless = "allow_keyless"
	SettingAnonAccess   = "anon_access"
)

// Access used if neither the operator nor the database says otherwise.
const (
	DefaultAllowKeyless = true
	DefaultAnonAccess   = ReadOnlyAccess
)

// StartupValue is a value given by flag, environment or config file.
type StartupValue[T any] struct {
	Value  T
	Source SettingSource
	// Name is what the operator set, e.g. "--anon-access".
	Name string
}

// AccessSettings are the access settings given at startup. Unlike a
// StaticSetting they win over the database, which applies where one is nil.
type AccessSettings struct {
	AllowKeyless *StartupValue[bool]
	AnonAccess   *StartupValue[AccessLevel]
}

// SettingActor is who changes a setting.
type SettingActor struct {
	ID         string
	Name       string
	AuthMethod string
}

// SettingChange records one change of a setting.
type SettingChange struct {
	ID    string
	Key   string
	Actor SettingActor
	// OldValue is empty if the database had no value.
	OldValue  string
	NewValue  string
	CreatedAt time.Time
}

// SettingChangeStore persists the audit trail of setting changes.
type SettingChangeStore interface {
	CreateSettingChange(ctx context.Context, c *SettingChange) error
	// ListSettingChanges returns up to limit records, newest first.
	ListSettingChanges(ctx context.Context, limit int) ([]*SettingChange, error)
}

// LocalOIDC is the sign-in configuration that the seed of local WorkFort mode
// gave. It is saved because the seed file is deleted after the first start.
type LocalOIDC struct {
	Issuer, JWKSURL, Audience string
}

// Keys in the settings table for LocalOIDC. Only the seed import sets them, and
// only local mode reads them.
const (
	SettingLocalOIDCIssuer   = "local_oidc_issuer"
	SettingLocalOIDCJWKSURL  = "local_oidc_jwks_url"
	SettingLocalOIDCAudience = "local_oidc_audience"
)

func (o *LocalOIDC) settings() map[string]*string {
	return map[string]*string{
		SettingLocalOIDCIssuer:   &o.Issuer,
		SettingLocalOIDCJWKSURL:  &o.JWKSURL,
		SettingLocalOIDCAudience: &o.Audience,
	}
}

// SaveLocalOIDC stores o.
func SaveLocalOIDC(ctx context.Context, store SettingStore, o LocalOIDC) error {
	for key, value := range o.settings() {
		if err := store.SetSetting(ctx, key, *value); err != nil {
			return fmt.Errorf("save setting %s: %w", key, err)
		}
	}
	return nil
}

// LoadLocalOIDC returns the stored values. Those never stored are empty.
func LoadLocalOIDC(ctx context.Context, store SettingStore) (LocalOIDC, error) {
	var o LocalOIDC
	for key, value := range o.settings() {
		stored, err := store.GetSetting(ctx, key)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return LocalOIDC{}, fmt.Errorf("read setting %s: %w", key, err)
		}
		*value = stored
	}
	return o, nil
}
