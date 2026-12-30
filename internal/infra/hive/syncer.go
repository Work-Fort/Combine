package hive

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	storeTimeout = 10 * time.Second
	// warnEvery limits how often a lasting problem is logged.
	warnEvery   = 15 * time.Minute
	maxErrorLen = 300
	// staleMin is the least time without a successful sync before the
	// health check warns; staleIntervals scales it with the interval.
	staleMin       = 5 * time.Minute
	staleIntervals = 5
)

var lastSuccessGauge = promauto.NewGauge(prometheus.GaugeOpts{
	Namespace: "combine",
	Subsystem: "hive",
	Name:      "sync_last_success_timestamp_seconds",
	Help:      "Unix time of the last successful Hive team sync",
})

// Store is the persistence the syncer needs.
type Store interface {
	domain.SettingStore
	domain.TeamDirectoryStore
}

// Syncer keeps the stored team directory up to date.
type Syncer struct {
	client *Client
	store  Store
	logger *log.Logger
	now    func() time.Time

	failing  bool
	stopped  bool
	lastWarn time.Time
	// repeated is from the last directory this process stored. The stored
	// teams no longer show it.
	repeated         []string
	lastRepeatedWarn time.Time
	// shared is what the last shared-project warning listed.
	shared         string
	lastSharedWarn time.Time
	wake           chan struct{}
	// syncing is held during a sync, and began counts them. Both keep Refresh and
	// Run apart.
	syncing sync.Mutex
	began   atomic.Uint64
	lastErr error
	beat    *domain.Heartbeat
}

var _ domain.TeamHistory = (*Syncer)(nil)

// NewSyncer returns a Syncer.
func NewSyncer(client *Client, store Store, logger *log.Logger) *Syncer {
	s := &Syncer{client: client, store: store, logger: logger, now: time.Now, wake: make(chan struct{}, 1)}
	s.beat = domain.NewHeartbeat(func() time.Time { return s.now() })
	return s
}

// Wake makes Run apply a changed interval to the current wait.
func (s *Syncer) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run syncs until ctx is done.
func (s *Syncer) Run(ctx context.Context) {
	for {
		s.report(ctx, s.Sync(ctx))
		if !s.wait(ctx, time.Now()) {
			return
		}
	}
}

// wait returns true once the interval has passed since last, or false if ctx
// is done.
func (s *Syncer) wait(ctx context.Context, last time.Time) bool {
	for {
		interval := domain.DefaultHiveSyncInterval
		if settings, err := domain.LoadTeamSyncSettings(ctx, s.store); err == nil {
			interval = settings.Interval
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Until(last.Add(interval))):
			return true
		case <-s.wake:
		}
	}
}

// Sync checks Hive once. Any failure leaves the stored teams and the time of
// the last successful check as they are.
func (s *Syncer) Sync(ctx context.Context) error {
	s.syncing.Lock()
	defer s.syncing.Unlock()
	_, err := s.syncOnce(ctx, false)
	return err
}

// FreshTeams implements domain.TeamHistory: it is Sync, but Hive sends the whole
// directory, also if the stored one is still current. The answer isn't shared, so it is
// never from before the call.
func (s *Syncer) FreshTeams(ctx context.Context) (*domain.TeamSnapshot, error) {
	s.syncing.Lock()
	defer s.syncing.Unlock()
	dir, err := s.syncOnce(ctx, true)
	if err != nil {
		return nil, err
	}
	return &domain.TeamSnapshot{Teams: dir.teams, Tip: dir.tip}, nil
}

// TeamCheckpoint implements domain.TeamHistory.
func (s *Syncer) TeamCheckpoint(ctx context.Context, seq uint64) (*domain.TeamHistoryCheckpoint, error) {
	return s.client.checkpoint(ctx, seq)
}

// Refresh is Sync for a caller that misses something in the stored teams. Callers
// that wait at the same time share one request to Hive, which starts after all of
// them asked.
func (s *Syncer) Refresh(ctx context.Context) error {
	before := s.began.Load()
	s.syncing.Lock()
	defer s.syncing.Unlock()
	if s.began.Load() > before && s.lastErr == nil {
		return nil
	}
	_, err := s.syncOnce(ctx, false)
	return err
}

// syncOnce needs syncing. It returns the directory if Hive sent it, which it always does
// if whole is set.
func (s *Syncer) syncOnce(ctx context.Context, whole bool) (dir *directory, err error) {
	s.began.Add(1)
	defer func() { s.lastErr = err }()
	dir, err = s.sync(ctx, whole)
	if err == nil || ctx.Err() != nil {
		return dir, err
	}
	reason := err.Error()
	if len(reason) > maxErrorLen {
		reason = reason[:maxErrorLen]
	}
	storeCtx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	return nil, errors.Join(err, s.store.RecordTeamSyncFailure(storeCtx, reason, s.now()))
}

func (s *Syncer) sync(ctx context.Context, whole bool) (*directory, error) {
	var etag string
	stored, err := s.store.GetTeamDirectory(ctx)
	switch {
	case err == nil && !whole && !stored.CheckedAt.IsZero() && !incomplete(stored.Teams):
		etag = stored.ETag
	case err != nil && !errors.Is(err, domain.ErrInvalidTeamDirectory):
		return nil, err
	}

	// The answer is at least as recent as the request.
	at := s.now()
	dir, err := s.client.fetch(ctx, etag)
	if err != nil {
		return nil, err
	}
	if dir == nil {
		if err := s.store.ConfirmTeamDirectory(ctx, etag, at); err != nil {
			return nil, err
		}
		s.warnShared(stored.Teams, false)
		if s.now().Sub(s.lastRepeatedWarn) >= warnEvery {
			s.warnRepeated()
		}
		return nil, nil
	}
	if err := s.store.ReplaceTeamDirectory(ctx, dir.etag, dir.teams, at); err != nil {
		return nil, err
	}
	s.logger.Info("synced teams from Hive", "teams", len(dir.teams), "etag", dir.etag)
	s.warnShared(dir.teams, true)
	s.repeated = dir.repeated
	s.warnRepeated()
	return dir, nil
}

// warnRepeated logs one warning if a team lists the same project more than once.
func (s *Syncer) warnRepeated() {
	if len(s.repeated) > 0 {
		s.lastRepeatedWarn = s.now()
		s.logger.Warn("a team lists the same project more than once in Hive, so only the first entry is used", "projects", strings.Join(s.repeated, "; "))
	}
}

// warnShared warns if several teams list the same project. Such a project has no
// owner until Hive's directory is corrected. It logs at once for a newly stored
// directory or a changed list, otherwise once every warnEvery.
func (s *Syncer) warnShared(teams []domain.Team, stored bool) {
	shared, now := strings.Join(sharedProjects(teams), "; "), s.now()
	if shared != "" && !stored && shared == s.shared && now.Sub(s.lastSharedWarn) < warnEvery {
		return
	}
	s.shared, s.lastSharedWarn = shared, now
	if shared != "" {
		s.logger.Warn("several teams list the same project in Hive, so it has no owner", "projects", shared)
	}
}

// sharedProjects describes each project that several teams list, with the slugs
// of all of them. Projects and slugs are sorted, so the order in Hive's answer
// makes no difference.
func sharedProjects(teams []domain.Team) []string {
	slugs := map[string][]string{}
	for _, t := range teams {
		for _, p := range t.Projects {
			slugs[p.ID] = append(slugs[p.ID], t.Slug)
		}
	}
	var out []string
	for _, id := range slices.Sorted(maps.Keys(slugs)) {
		if len(slugs[id]) > 1 {
			slices.Sort(slugs[id])
			out = append(out, fmt.Sprintf("%s (teams %s)", id, strings.Join(slugs[id], ", ")))
		}
	}
	return out
}

// incomplete reports whether an older version of Combine stored teams. It left
// out the projects or their Leads, so the same ETag must not confirm its copy.
func incomplete(teams []domain.Team) bool {
	return slices.ContainsFunc(teams, func(t domain.Team) bool {
		return t.Projects == nil || slices.ContainsFunc(t.Projects, func(p domain.TeamProject) bool { return p.LeadAgentIDs == nil })
	})
}

// report logs the first failure, then one every warnEvery, the moment team
// grants stop, and the recovery.
func (s *Syncer) report(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		s.beat.Success()
		lastSuccessGauge.Set(float64(s.beat.LastSuccess().Unix()))
		if s.failing {
			s.logger.Info("Hive team sync recovered")
		}
		s.failing, s.stopped = false, false
		return
	}
	// The cause may name Hive's address, which stays out of the
	// unauthenticated health endpoint.
	s.beat.Failure("the last sync failed")
	now := s.now()
	state, stopped := s.describe(ctx, now)
	if s.failing && stopped == s.stopped && now.Sub(s.lastWarn) < warnEvery {
		return
	}
	s.failing, s.stopped, s.lastWarn = true, stopped, now
	if stopped {
		s.logger.Error("Hive team sync is failing", "err", err, "team_grants", state)
		return
	}
	s.logger.Warn("Hive team sync is failing", "err", err, "team_grants", state)
}

func (s *Syncer) describe(ctx context.Context, now time.Time) (state string, stopped bool) {
	dir, err := s.store.GetTeamDirectory(ctx)
	if err != nil {
		return "unknown", false
	}
	if dir.CheckedAt.IsZero() {
		return "off until the first successful sync", true
	}
	settings, err := domain.LoadTeamSyncSettings(ctx, s.store)
	if err != nil {
		return "unknown", false
	}
	left := dir.CheckedAt.Add(settings.StaleAfter).Sub(now)
	if left <= 0 {
		return "stopped: no successful check since " + dir.CheckedAt.UTC().Format(time.RFC3339), true
	}
	return fmt.Sprintf("stop in %s unless the sync recovers", left.Round(time.Second)), false
}

// HealthCheck warns once no sync has succeeded for max(5 × interval, 5m). It
// never reports an error: Hive being down must not make Combine look down.
func (s *Syncer) HealthCheck(ctx context.Context) domain.HealthResult {
	interval := domain.DefaultHiveSyncInterval
	if settings, err := domain.LoadTeamSyncSettings(ctx, s.store); err == nil {
		interval = settings.Interval
	}
	return s.beat.Check(max(staleIntervals*interval, staleMin))
}
