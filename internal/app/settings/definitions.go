package settings

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/robfig/cron/v3"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Bounds of the values that may be saved. They do not apply to flags, which
// keep working as they always did.
const (
	MinScheduleInterval   = time.Minute
	MaxMaintenanceWorkers = 64

	maxScheduleLen   = 200
	scheduleDisabled = "disabled"
)

// Definition describes a setting that administrators may change.
type Definition struct {
	Key         string
	Description string
	Default     string
	format
}

// format is how the text of a value is read.
type format struct {
	Type combinev1.SettingValueType
	// AllowedValues lists every accepted value of a choice.
	AllowedValues []string
	// parse validates a value and returns its canonical form.
	parse func(string) (string, error)
}

var (
	schedule  = format{Type: combinev1.SettingValueType_SETTING_VALUE_TYPE_SCHEDULE, parse: parseSchedule}
	refFormat = format{
		Type:          combinev1.SettingValueType_SETTING_VALUE_TYPE_CHOICE,
		AllowedValues: []string{domain.RefFormatFiles, domain.RefFormatReftable},
		parse:         parseRefFormat,
	}
)

func text(parse func(string) (string, error)) format {
	return format{Type: combinev1.SettingValueType_SETTING_VALUE_TYPE_TEXT, parse: parse}
}

func size(parse func(string) (string, error)) format {
	return format{Type: combinev1.SettingValueType_SETTING_VALUE_TYPE_SIZE, parse: parse}
}

func integer(lowest, highest int) format {
	return format{Type: combinev1.SettingValueType_SETTING_VALUE_TYPE_INTEGER, parse: intParser(lowest, highest)}
}

func duration(validate func(time.Duration) error) format {
	return format{Type: combinev1.SettingValueType_SETTING_VALUE_TYPE_DURATION, parse: durationParser(validate)}
}

// definitions lists the managed settings. allow_keyless and anon_access share
// the table but control access, so they are deliberately absent.
var definitions = []Definition{
	{domain.SettingGitMaintenanceSchedule, "Cron schedule of the background git maintenance, or disabled", "@every 1h", schedule},
	{domain.SettingGitMaintenanceWorkers, fmt.Sprintf("Repositories maintained at once (1 to %d), from the next run", MaxMaintenanceWorkers), "2", integer(1, MaxMaintenanceWorkers)},
	{domain.SettingUpstreamSyncSchedule, "Cron schedule of the upstream sync of repositories whose sync mode is auto, or disabled", "@every 10m", schedule},
	{domain.SettingMirrorPullSchedule, "Cron schedule for updating pull mirrors, or disabled", "@every 10m", schedule},
	{domain.SettingGitRefFormat, "Ref storage of new and imported repositories (reftable or files)", domain.RefFormatReftable, refFormat},
	{domain.SettingForgeDriftSchedule, "Cron schedule of the report of forge settings drift, or disabled", "@every 1h", schedule},
	{
		domain.SettingForgePublishIdentity, "Forge actors Combine publishes as, for the branch rule lockout guard: comma-separated [owner=]type:id (e.g. app:123456)", "",
		text(parsePublishIdentity),
	},
	{
		domain.SettingUpstreamTokenFiles, "Token files on the server for upstream owners (GitHub orgs and users): comma-separated OWNER=PATH entries and at most one bare PATH, the default for other owners. Files are read on each use", "",
		text(parseUpstreamTokenFiles),
	},
	{
		domain.SettingUpstreamEventsPollInterval, "How often to poll each GitHub upstream for events (0 disables, minimum 10s)", domain.DefaultUpstreamEventsPollInterval.String(),
		duration(domain.ValidateUpstreamEventsPollInterval),
	},
	{
		domain.SettingUpstreamEventsRetentionDays, "Days to keep upstream events (0 keeps them forever)", strconv.Itoa(domain.DefaultUpstreamEventsRetentionDays),
		integer(0, domain.MaxUpstreamEventsRetentionDays),
	},
	{
		domain.SettingWebBundleBudget, "Space for all web bundles together, counting uploads in progress (e.g. 100GiB). Uploads over it are refused; nothing is deleted to make room", domain.DefaultWebBundleBudget,
		size(parseWebBundleBudget),
	},
	{
		domain.SettingCIMaxReruns, fmt.Sprintf("How often the failed CI jobs of one head commit may be re-run through Combine (0 to %d; 0 allows none)", domain.MaxCIMaxReruns),
		strconv.Itoa(domain.DefaultCIMaxReruns), integer(0, domain.MaxCIMaxReruns),
	},
	{domain.SettingWebBundleCleanupSchedule, "Cron schedule of the removal of web bundles that are no longer needed, or disabled", "@every 1h", schedule},
	{
		domain.SettingWebBundleKeepUnpromoted, fmt.Sprintf("Newest never promoted web bundles to keep per app (1 to %d). Those ever promoted are always kept", domain.MaxWebBundleKeepUnpromoted),
		strconv.Itoa(domain.DefaultWebBundleKeepUnpromoted), integer(1, domain.MaxWebBundleKeepUnpromoted),
	},
	{
		domain.SettingAppStateSnapshotFiles, fmt.Sprintf("Files that one snapshot of app state may have (1 to %d)", domain.MaxAppStateSnapshotFiles),
		strconv.Itoa(domain.DefaultAppStateSnapshotFiles), integer(1, domain.MaxAppStateSnapshotFiles),
	},
	{domain.SettingAppStateSnapshotSize, "Size that one snapshot of app state may have (at most 1GiB)", domain.DefaultAppStateSnapshotSize, size(parseAppStateSnapshotSize)},
	{
		domain.SettingAppStateUserLimit, "Space for the app state of each user (e.g. 512MiB). Writes over it are refused; nothing is deleted to make room", domain.DefaultAppStateUserLimit,
		size(parseWebBundleBudget),
	},
	{
		domain.SettingAppStateBudget, "Space for the app state of all users together (e.g. 20GiB). Writes over it are refused; nothing is deleted to make room", domain.DefaultAppStateBudget,
		size(parseWebBundleBudget),
	},
	{
		domain.SettingAppStateWritesPerMinute, fmt.Sprintf("How often a slot of app state can be written in a minute (1 to %d)", domain.MaxAppStateWritesPerMinute),
		strconv.Itoa(domain.DefaultAppStateWritesPerMinute), integer(1, domain.MaxAppStateWritesPerMinute),
	},
	{
		domain.SettingAppStateKeepSnapshots, fmt.Sprintf("Newest snapshots of app state to keep per slot (1 to %d). Conflicts are kept besides, until the user discards them", domain.MaxAppStateKeepSnapshots),
		strconv.Itoa(domain.DefaultAppStateKeepSnapshots), integer(1, domain.MaxAppStateKeepSnapshots),
	},
	{
		domain.SettingAppStateInvitationDays, fmt.Sprintf("Days that an invitation to a shared snapshot of app state can be accepted (1 to %d). It applies to new invitations", domain.MaxAppStateInvitationDays),
		strconv.Itoa(domain.DefaultAppStateInvitationDays), integer(1, domain.MaxAppStateInvitationDays),
	},
	{
		domain.SettingImportMaxSize, "Size that one import of a repository in the background may have on the disk (e.g. 5GiB). A larger one fails", domain.DefaultImportMaxSize,
		size(parseImportMaxSize),
	},
	{
		domain.SettingImportMaxDuration, fmt.Sprintf("How long an import in the background may fetch (%s to %s). A longer one fails", domain.MinImportDuration, domain.MaxImportDuration), domain.DefaultImportMaxDuration.String(),
		duration(func(d time.Duration) error {
			if d < domain.MinImportDuration || d > domain.MaxImportDuration {
				return fmt.Errorf("must be from %s to %s", domain.MinImportDuration, domain.MaxImportDuration)
			}
			return nil
		}),
	},
	{
		domain.SettingImportMaxConcurrent, fmt.Sprintf("Imports that may run in the background at once (1 to %d). Another one is refused", domain.MaxImportMaxConcurrent),
		strconv.Itoa(domain.DefaultImportMaxConcurrent), integer(1, domain.MaxImportMaxConcurrent),
	},
	{
		domain.SettingHiveSyncInterval, fmt.Sprintf("How often to sync teams from Hive (%s to %s)", domain.MinHiveSyncInterval, domain.MaxHiveSyncInterval), domain.DefaultHiveSyncInterval.String(),
		duration(func(d time.Duration) error {
			return domain.TeamSyncSettings{Interval: d, StaleAfter: domain.DefaultHiveTeamStaleAfter}.Validate()
		}),
	},
	{
		domain.SettingHiveTeamStaleAfter, fmt.Sprintf("How long team grants outlive the last successful sync (%s to %s)", domain.MinHiveTeamStaleAfter, domain.MaxHiveTeamStaleAfter), domain.DefaultHiveTeamStaleAfter.String(),
		duration(func(d time.Duration) error {
			return domain.TeamSyncSettings{Interval: domain.DefaultHiveSyncInterval, StaleAfter: d}.Validate()
		}),
	},
}

func definition(key string) (Definition, error) {
	for _, d := range definitions {
		if d.Key == key {
			return d, nil
		}
	}
	return Definition{}, fmt.Errorf("%w: setting %q", domain.ErrNotFound, key)
}

// ScheduleDisabled reports whether a schedule turns its job off.
func ScheduleDisabled(spec string) bool {
	return spec == "" || strings.EqualFold(spec, scheduleDisabled) || strings.EqualFold(spec, "off")
}

func parseSchedule(spec string) (string, error) {
	if spec == "" {
		return "", errors.New("must be a cron schedule or disabled")
	}
	if ScheduleDisabled(spec) {
		return scheduleDisabled, nil
	}
	if len(spec) > maxScheduleLen {
		return "", fmt.Errorf("must be at most %d characters", maxScheduleLen)
	}
	// The cron parser panics on a time zone without a schedule.
	if (strings.HasPrefix(spec, "TZ=") || strings.HasPrefix(spec, "CRON_TZ=")) && !strings.Contains(spec, " ") {
		return "", errors.New("a time zone must be followed by a schedule")
	}
	schedule, err := cron.ParseStandard(spec)
	if err != nil {
		return "", err
	}
	// The parser silently raises shorter, even negative, intervals to a
	// second, so check what was written.
	if i := strings.Index(spec, "@every "); i >= 0 {
		d, err := time.ParseDuration(strings.TrimSpace(spec[i+len("@every "):]))
		if err != nil {
			return "", err
		}
		if d < MinScheduleInterval {
			return "", fmt.Errorf("interval must be at least %s", MinScheduleInterval)
		}
	}
	if schedule.Next(time.Now()).IsZero() {
		return "", errors.New("schedule never runs")
	}
	return spec, nil
}

func parsePublishIdentity(v string) (string, error) {
	ids, err := domain.ParseForgePublishIdentities(v)
	if err != nil {
		return "", err
	}
	var parts []string
	for owner, actors := range ids {
		for _, a := range actors {
			entry := a.Type + ":" + a.ID
			if owner != "" {
				entry = owner + "=" + entry
			}
			parts = append(parts, entry)
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, ","), nil
}

func parseUpstreamTokenFiles(v string) (string, error) {
	files, err := domain.ParseUpstreamTokenFiles(v)
	return files.String(), err
}

func parseRefFormat(v string) (string, error) {
	return v, domain.ValidateRefFormat(v)
}

func parseWebBundleBudget(v string) (string, error) {
	n, err := domain.ParseWebBundleBudget(v)
	return domain.FormatWebBundleBudget(n), err
}

func parseImportMaxSize(v string) (string, error) {
	n, err := domain.ParseWebBundleBudget(v)
	if err != nil || n < 1 {
		return "", errors.New("must be a size above 0, such as 5GiB")
	}
	return domain.FormatWebBundleBudget(n), nil
}

func parseAppStateSnapshotSize(v string) (string, error) {
	n, err := domain.ParseWebBundleBudget(v)
	if err != nil || n < 1 || n > domain.MaxAppStateSnapshotSize {
		return "", errors.New("must be a size from 1 to 1GiB, such as 32MiB")
	}
	return domain.FormatWebBundleBudget(n), nil
}

func intParser(lowest, highest int) func(string) (string, error) {
	return func(v string) (string, error) {
		n, err := strconv.Atoi(v)
		if err != nil || n < lowest || n > highest {
			return "", fmt.Errorf("must be a whole number from %d to %d", lowest, highest)
		}
		return strconv.Itoa(n), nil
	}
}

func durationParser(validate func(time.Duration) error) func(string) (string, error) {
	return func(v string) (string, error) {
		d, err := time.ParseDuration(v)
		if err != nil {
			return "", errors.New("must be a duration such as 30s or 1h")
		}
		return d.String(), validate(d)
	}
}
