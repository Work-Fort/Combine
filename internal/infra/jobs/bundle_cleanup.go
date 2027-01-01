package jobs

import (
	"context"
	"sync/atomic"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
)

func init() {
	Register("web-bundle-cleanup", func() Runner { return &bundleCleanup{} })
}

// bundleCleanup removes web bundles that are no longer needed.
type bundleCleanup struct {
	running atomic.Bool
}

// Setting returns the key of the web bundle cleanup schedule.
func (c *bundleCleanup) Setting() string { return domain.SettingWebBundleCleanupSchedule }

// Func returns the cron runner removing the bundles.
func (c *bundleCleanup) Func(ctx context.Context) func() {
	logger := log.FromContext(ctx).WithPrefix("jobs.web_bundle_cleanup")
	b := backend.FromContext(ctx)
	return func() {
		if !c.running.CompareAndSwap(false, true) {
			logger.Debug("skipping web bundle cleanup: previous run still active")
			return
		}
		defer c.running.Store(false)
		if _, err := b.Bundles().Cleanup(ctx, "schedule", false); err != nil && ctx.Err() == nil {
			logger.Error("failed to remove old web bundles", "err", err)
		}
	}
}
