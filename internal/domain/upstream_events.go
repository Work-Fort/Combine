package domain

import (
	"errors"
	"fmt"
	"time"
)

// Keys in the settings table that tune the upstream event poller. They are
// re-read while the daemon runs, so changes need no restart.
const (
	// SettingUpstreamEventsPollInterval is a Go duration; 0 disables polling.
	SettingUpstreamEventsPollInterval = "upstream_events_poll_interval"
	// SettingUpstreamEventsRetentionDays is a number of days; 0 keeps events forever.
	SettingUpstreamEventsRetentionDays = "upstream_events_retention_days"
)

// Defaults for the upstream event settings.
const (
	DefaultUpstreamEventsPollInterval  = 60 * time.Second
	DefaultUpstreamEventsRetentionDays = 30
	DefaultUpstreamReleaseWorkflow     = "Release"
)

// Bounds of the upstream event settings.
const (
	MinUpstreamEventsPollInterval  = 10 * time.Second
	MaxUpstreamEventsRetentionDays = 36500
)

// ValidateUpstreamEventsPollInterval checks the bounds.
func ValidateUpstreamEventsPollInterval(d time.Duration) error {
	if d != 0 && d < MinUpstreamEventsPollInterval {
		return fmt.Errorf("poll interval must be 0 (disabled) or at least %s", MinUpstreamEventsPollInterval)
	}
	return nil
}

// ErrUpstreamFeedChanged means the feed was reset, deleted or advanced by
// someone else since the poll began, so the poll's results must be dropped.
var ErrUpstreamFeedChanged = errors.New("upstream event feed changed during poll")

// UpstreamEvent is one entry of a repository's ordered upstream event feed.
// Fields that do not apply to an event type are empty or zero, never omitted.
type UpstreamEvent struct {
	Seq               int64     `json:"seq"`
	ID                string    `json:"id"`
	Source            string    `json:"source"`
	Repo              string    `json:"repo"`
	UpstreamRepo      string    `json:"upstream_repo"`
	Type              string    `json:"type"`
	Action            string    `json:"action"`
	Result            string    `json:"result"`
	OccurredAt        time.Time `json:"occurred_at"`
	RecordedAt        time.Time `json:"recorded_at"`
	Backfill          bool      `json:"backfill"`
	Actor             string    `json:"actor"`
	AuthorAssociation string    `json:"author_association"`
	URL               string    `json:"url"`
	Title             string    `json:"title"`
	CommitSHA         string    `json:"commit_sha"`
	Branch            string    `json:"branch"`
	HeadRepo          string    `json:"head_repo"`
	// TargetBranch is the branch a pull request merges into. It is set only
	// on pull_request events, and empty on those stored before it was added.
	TargetBranch string `json:"target_branch"`
	Number       int64  `json:"number"`
	RunID        int64  `json:"run_id"`
	RunAttempt   int64  `json:"run_attempt"`
	Tag          string `json:"tag"`
	// UpstreamRepoID and HeadRepoID are the forge's own IDs of UpstreamRepo and
	// HeadRepo, which stay when those are renamed. They are empty on events stored
	// before they were added.
	UpstreamRepoID string `json:"upstream_repo_id"`
	HeadRepoID     string `json:"head_repo_id"`
	// MergeSHA is the commit that a merged pull request became.
	MergeSHA string `json:"merge_sha"`
}

// UpstreamEventPage is one page of a repository's feed, oldest event first.
type UpstreamEventPage struct {
	Events    []*UpstreamEvent `json:"events"`
	FeedID    string           `json:"feed_id"`
	NextAfter int64            `json:"next_after"`
	OldestSeq int64            `json:"oldest_seq"`
	LatestSeq int64            `json:"latest_seq"`
	HasMore   bool             `json:"has_more"`
}

// UpstreamFeed identifies a repository's feed. Version changes with every
// committed poll and guards against concurrent pollers.
type UpstreamFeed struct {
	RepoID  int64
	FeedID  string
	Version int64
}

// UpstreamPollState is the poll state of one source of a repository.
type UpstreamPollState struct {
	Source string
	// State is the poller's cursor data, opaque to the store.
	State         string
	Status        string
	Error         string
	LastPollAt    time.Time
	LastSuccessAt time.Time
}

// UpstreamItem is the last known state of one upstream object (issue, pull
// request, commit's workflow runs, release), used to derive changes.
type UpstreamItem struct {
	Kind string
	Key  string
	Data string
	// Active items may still produce events on their own and are never pruned.
	Active bool
}

// UpstreamPollCommit is everything one source's poll produced. The store
// applies it atomically.
type UpstreamPollCommit struct {
	Feed       *UpstreamFeed
	State      *UpstreamPollState
	Items      []*UpstreamItem
	Events     []*UpstreamEvent
	RecordedAt time.Time
}
