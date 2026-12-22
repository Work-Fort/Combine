package hive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/health"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

var bundlesSuccessGauge = promauto.NewGauge(prometheus.GaugeOpts{
	Namespace: "combine",
	Subsystem: "hive",
	Name:      "bundles_last_success_timestamp_seconds",
	Help:      "Unix time of the last successful fetch of Hive's permission bundles",
})

// BundleStore is the persistence the bundle syncer needs.
type BundleStore interface {
	domain.SettingStore
	domain.PolicyBundleStore
}

// BundleSyncer keeps the stored copy of Hive's permission bundles up to date. It
// is separate from Syncer, so neither copy ages because the other one fails.
type BundleSyncer struct {
	client *Client
	store  BundleStore
	logger *log.Logger
	now    func() time.Time

	started time.Time
	// version and maxAge are those of the last copy fetched since start.
	version  string
	maxAge   time.Duration
	failing  bool
	lastWarn time.Time
	wake     chan struct{}

	// parsed saves health checks from parsing an unchanged copy.
	parsed atomic.Pointer[policy.Bundles]
}

// NewBundleSyncer returns a BundleSyncer.
func NewBundleSyncer(client *Client, store BundleStore, logger *log.Logger) *BundleSyncer {
	return &BundleSyncer{client: client, store: store, logger: logger, now: time.Now, started: time.Now(), wake: make(chan struct{}, 1)}
}

// Wake makes Run apply a changed interval to the current wait.
func (s *BundleSyncer) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run syncs until ctx is done.
func (s *BundleSyncer) Run(ctx context.Context) {
	// A copy kept from before a restart still has its age.
	if stored, err := s.store.GetPolicyBundles(ctx); err == nil && !stored.CheckedAt.IsZero() {
		bundlesSuccessGauge.Set(float64(stored.CheckedAt.Unix()))
	}
	for {
		s.report(ctx, s.Sync(ctx))
		if !s.wait(ctx, time.Now()) {
			return
		}
	}
}

// wait returns true once the interval has passed since last, or false if ctx
// is done.
func (s *BundleSyncer) wait(ctx context.Context, last time.Time) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Until(last.Add(s.interval(ctx)))):
			return true
		case <-s.wake:
		}
	}
}

// interval is that of the team sync, but short enough to renew the copy twice
// within its max age.
func (s *BundleSyncer) interval(ctx context.Context) time.Duration {
	interval := domain.DefaultHiveSyncInterval
	if settings, err := domain.LoadTeamSyncSettings(ctx, s.store); err == nil {
		interval = settings.Interval
	}
	if s.maxAge > 0 {
		interval = min(interval, max(s.maxAge/2, domain.MinHiveSyncInterval))
	}
	return interval
}

// Sync fetches the bundles once. Any failure leaves the stored copy and the time
// of the last successful fetch as they are.
func (s *BundleSyncer) Sync(ctx context.Context) error {
	err := s.sync(ctx)
	if err == nil || ctx.Err() != nil {
		return err
	}
	reason := err.Error()
	if len(reason) > maxErrorLen {
		reason = strings.ToValidUTF8(reason[:maxErrorLen], "")
	}
	storeCtx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	return errors.Join(err, s.store.RecordPolicyBundlesFailure(storeCtx, reason, s.now()))
}

func (s *BundleSyncer) sync(ctx context.Context) error {
	// The answer is at least as recent as the request.
	at := s.now()
	body, err := s.client.get(ctx, bundlesPath, "", "bundles")
	if err != nil {
		return err
	}
	bundles, err := policy.ParseBundles(body)
	if err != nil {
		return err
	}
	if err := s.store.ReplacePolicyBundles(ctx, string(body), at); err != nil {
		return err
	}
	bundlesSuccessGauge.Set(float64(at.Unix()))
	if s.maxAge = bundles.MaxAge(); bundles.ID() != s.version {
		s.version = bundles.ID()
		s.logger.Info("fetched permission bundles from Hive", "version", s.version, "max_age", s.maxAge)
		for _, problem := range bundles.Problems() {
			s.logger.Warn("ignoring part of Hive's permission bundles", "version", s.version, "problem", problem)
		}
	}
	return nil
}

// report logs the first failure, then one every warnEvery, and the recovery.
func (s *BundleSyncer) report(ctx context.Context, err error) {
	switch now := s.now(); {
	case ctx.Err() != nil:
	case err == nil:
		if s.failing {
			s.logger.Info("Hive bundle sync recovered")
		}
		s.failing = false
	case !s.failing || now.Sub(s.lastWarn) >= warnEvery:
		s.failing, s.lastWarn = true, now
		s.logger.Warn("Hive bundle sync is failing", "err", err, "health", s.HealthCheck(ctx).Message)
	}
}

// HealthCheck reports the age of the stored copy. It warns once the copy is past
// its max age, or if there is none some time after the start. It never reports an
// error: Hive being down must not make Combine look down. The message leaves out
// the cause, which may name Hive's address.
func (s *BundleSyncer) HealthCheck(ctx context.Context) health.Result {
	bundles, err := policy.LoadBundles(ctx, s.store, true, s.parsed.Load())
	if err != nil {
		return health.Result{Severity: health.SeverityWarning, Message: "the cached bundles cannot be read"}
	}
	s.parsed.Store(bundles)
	switch bundles.State() {
	case policy.BundlesActive:
		return health.Result{Severity: health.SeverityOK, Message: "cached bundles are " + roundAge(bundles.Age()) + " old"}
	case policy.BundlesStale:
		return health.Result{Severity: health.SeverityWarning, Message: fmt.Sprintf(
			"cached bundles are %s old, past their max age of %s: privileged grants from bundles have stopped", roundAge(bundles.Age()), bundles.MaxAge())}
	}
	if s.now().Sub(s.started) < staleMin {
		return health.Result{Severity: health.SeverityOK, Message: "waiting for the first bundles"}
	}
	return health.Result{Severity: health.SeverityWarning, Message: "no bundles have ever been fetched"}
}

func roundAge(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	return d.Round(time.Minute).String()
}
