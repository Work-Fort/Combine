package hive

import (
	"context"
	"errors"
	"fmt"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	storeTimeout = 10 * time.Second
	// warnEvery limits how often a lasting failure is logged.
	warnEvery   = 15 * time.Minute
	maxErrorLen = 300
)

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
	wake     chan struct{}
}

// NewSyncer returns a Syncer.
func NewSyncer(client *Client, store Store, logger *log.Logger) *Syncer {
	return &Syncer{client: client, store: store, logger: logger, now: time.Now, wake: make(chan struct{}, 1)}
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
	err := s.sync(ctx)
	if err == nil || ctx.Err() != nil {
		return err
	}
	reason := err.Error()
	if len(reason) > maxErrorLen {
		reason = reason[:maxErrorLen]
	}
	storeCtx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	return errors.Join(err, s.store.RecordTeamSyncFailure(storeCtx, reason, s.now()))
}

func (s *Syncer) sync(ctx context.Context) error {
	var etag string
	stored, err := s.store.GetTeamDirectory(ctx)
	switch {
	case err == nil && !stored.CheckedAt.IsZero():
		etag = stored.ETag
	case err != nil && !errors.Is(err, domain.ErrInvalidTeamDirectory):
		return err
	}

	// The answer is at least as recent as the request.
	at := s.now()
	dir, err := s.client.fetch(ctx, etag)
	if err != nil {
		return err
	}
	if dir == nil {
		return s.store.ConfirmTeamDirectory(ctx, etag, at)
	}
	if err := s.store.ReplaceTeamDirectory(ctx, dir.etag, dir.teams, at); err != nil {
		return err
	}
	s.logger.Info("synced teams from Hive", "teams", len(dir.teams), "etag", dir.etag)
	return nil
}

// report logs the first failure, then one every warnEvery, the moment team
// grants stop, and the recovery.
func (s *Syncer) report(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	if err == nil {
		if s.failing {
			s.logger.Info("Hive team sync recovered")
		}
		s.failing, s.stopped = false, false
		return
	}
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
