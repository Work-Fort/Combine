package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Kinds of team principals.
const (
	PrincipalAgent = "agent"
	PrincipalUser  = "user"
)

// Principal is a verified caller as Hive names its team members: an agent by
// the name in its client certificate, a user by their OIDC subject. The zero
// value means the credential proves neither, and matches no team.
type Principal struct {
	Kind string `json:"kind"`
	ID   string `json:"principal"`
}

// Valid reports whether p can be a team member.
func (p Principal) Valid() bool {
	return (p.Kind == PrincipalAgent || p.Kind == PrincipalUser) && p.ID != ""
}

// TeamMember is one member of a team. Username is informational: it must never
// grant anything.
type TeamMember struct {
	Principal
	Username string `json:"username"`
}

// TeamProject is a project that a team owns. Match it by ID only: the name can
// change.
type TeamProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// LeadAgentIDs are the agents that were Leads of the project at the last sync.
	// They must never allow anything: ask ProjectLeadDirectory, which uses them
	// only if Hive confirms them. Nil only in a copy stored before Combine kept them.
	LeadAgentIDs []string `json:"lead_agent_ids"`
}

// Team is a team owned by Hive.
type Team struct {
	ID          string       `json:"id"`
	Slug        string       `json:"slug"`
	DisplayName string       `json:"display_name"`
	Members     []TeamMember `json:"members"`
	// Projects is nil only in a copy stored before Combine kept projects.
	Projects []TeamProject `json:"projects"`
	// CreatedSeq is the number of the team in the order in which Hive created them,
	// from 1, and CreationHistoryDigest the digest of Hive's history up to it. They
	// are empty if Hive didn't send them. Only a TeamSnapshot proves anything.
	CreatedSeq            uint64 `json:"created_seq,omitempty"`
	CreationHistoryDigest string `json:"creation_history_digest,omitempty"`
}

// TeamDirectory is the local copy of Hive's teams and the state of its sync.
type TeamDirectory struct {
	// ETag is opaque; compare it for equality only.
	ETag  string
	Teams []Team
	// CheckedAt is when Hive last confirmed Teams. It is zero if it never did.
	CheckedAt time.Time
	// LastAttemptAt and LastError describe the latest attempt. LastError is
	// empty when it succeeded.
	LastAttemptAt time.Time
	LastError     string
}

// ErrInvalidTeamDirectory means the stored directory cannot be decoded. The
// next sync replaces it.
var ErrInvalidTeamDirectory = errors.New("stored team directory is invalid")

// TeamDirectoryStore persists the copy of Hive's team directory. Git hooks read
// it from their own process.
type TeamDirectoryStore interface {
	GetTeamDirectory(ctx context.Context) (*TeamDirectory, error)
	// ReplaceTeamDirectory atomically replaces the teams, ETag and last check.
	ReplaceTeamDirectory(ctx context.Context, etag string, teams []Team, at time.Time) error
	// ConfirmTeamDirectory records that the directory with this ETag is still
	// current. It returns ErrNotFound if another one is stored.
	ConfirmTeamDirectory(ctx context.Context, etag string, at time.Time) error
	// RecordTeamSyncFailure leaves the teams and the last check untouched.
	RecordTeamSyncFailure(ctx context.Context, reason string, at time.Time) error
}

// Keys in the settings table that tune the Hive team sync, as Go durations.
// They are re-read while the daemon runs, so changes need no restart.
const (
	SettingHiveSyncInterval   = "hive_sync_interval"
	SettingHiveTeamStaleAfter = "hive_team_stale_after"
)

// Defaults and bounds of the Hive team sync settings.
const (
	DefaultHiveSyncInterval   = 30 * time.Second
	MinHiveSyncInterval       = 5 * time.Second
	MaxHiveSyncInterval       = 15 * time.Minute
	DefaultHiveTeamStaleAfter = 24 * time.Hour
	MinHiveTeamStaleAfter     = time.Hour
	MaxHiveTeamStaleAfter     = 7 * 24 * time.Hour
)

// TeamSyncSettings tunes the Hive team sync.
type TeamSyncSettings struct {
	Interval time.Duration
	// StaleAfter is how long team grants outlive the last successful check.
	StaleAfter time.Duration
}

// Validate checks the bounds.
func (s TeamSyncSettings) Validate() error {
	if s.Interval < MinHiveSyncInterval || s.Interval > MaxHiveSyncInterval {
		return fmt.Errorf("%s must be between %s and %s", SettingHiveSyncInterval, MinHiveSyncInterval, MaxHiveSyncInterval)
	}
	if s.StaleAfter < MinHiveTeamStaleAfter || s.StaleAfter > MaxHiveTeamStaleAfter {
		return fmt.Errorf("%s must be between %s and %s", SettingHiveTeamStaleAfter, MinHiveTeamStaleAfter, MaxHiveTeamStaleAfter)
	}
	return nil
}

// LoadTeamSyncSettings reads the settings. A missing or malformed value falls
// back to its default and one out of bounds to the nearest bound.
func LoadTeamSyncSettings(ctx context.Context, store SettingStore) (TeamSyncSettings, error) {
	read := func(key string, def, lowest, highest time.Duration) (time.Duration, error) {
		raw, err := store.GetSetting(ctx, key)
		if errors.Is(err, ErrNotFound) {
			return def, nil
		}
		if err != nil {
			return 0, fmt.Errorf("read setting %s: %w", key, err)
		}
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil {
			return def, nil //nolint:nilerr // documented fallback
		}
		return min(max(d, lowest), highest), nil
	}
	var s TeamSyncSettings
	var err error
	if s.Interval, err = read(SettingHiveSyncInterval, DefaultHiveSyncInterval, MinHiveSyncInterval, MaxHiveSyncInterval); err != nil {
		return s, err
	}
	s.StaleAfter, err = read(SettingHiveTeamStaleAfter, DefaultHiveTeamStaleAfter, MinHiveTeamStaleAfter, MaxHiveTeamStaleAfter)
	return s, err
}
