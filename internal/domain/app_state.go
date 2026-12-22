package domain

// Settings of the module for app state. They are named web_app_state_* because
// app_state_* is reserved for the module's own tables.
const (
	// SettingAppStateSnapshotFiles limits the files of one snapshot.
	SettingAppStateSnapshotFiles = "web_app_state_snapshot_files"
	// SettingAppStateSnapshotSize limits the bytes of one snapshot.
	SettingAppStateSnapshotSize = "web_app_state_snapshot_size"
	// SettingAppStateUserLimit limits the bytes of each user.
	SettingAppStateUserLimit = "web_app_state_user_limit"
	// SettingAppStateBudget limits the bytes of all users together.
	SettingAppStateBudget = "web_app_state_budget"
	// SettingAppStateWritesPerMinute limits how often a slot is written.
	SettingAppStateWritesPerMinute = "web_app_state_writes_per_minute"
	// SettingAppStateKeepSnapshots is how many snapshots a slot keeps, besides
	// conflicts.
	SettingAppStateKeepSnapshots = "web_app_state_keep_snapshots"
	// SettingAppStateInvitationDays is how long an invitation to a snapshot can
	// be accepted.
	SettingAppStateInvitationDays = "web_app_state_invitation_days"
)

// These apply until an administrator sets others.
const (
	DefaultAppStateSnapshotFiles = 256
	DefaultAppStateSnapshotSize  = "32MiB"
	DefaultAppStateUserLimit     = "512MiB"
	DefaultAppStateBudget        = "20GiB"
	// LocalAppStateBudget is the default in local mode, on a personal computer.
	LocalAppStateBudget            = "5GiB"
	DefaultAppStateWritesPerMinute = 30
	DefaultAppStateKeepSnapshots   = 10
	DefaultAppStateInvitationDays  = 14
)

// The most that may be set.
const (
	MaxAppStateSnapshotFiles   = 1000
	MaxAppStateSnapshotSize    = 1 << 30
	MaxAppStateWritesPerMinute = 1000
	MaxAppStateKeepSnapshots   = 1000
	MaxAppStateInvitationDays  = 365
)
