package jobs

import (
	"context"
	"sync/atomic"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
)

func init() {
	Register("forge-drift", func() Runner { return &forgeDrift{} })
}

// forgeDrift reports how far repositories' forge settings drifted from their
// desired settings. It never changes the forge.
type forgeDrift struct {
	running atomic.Bool
}

// Setting returns the key of the forge drift report schedule.
func (f *forgeDrift) Setting() string { return domain.SettingForgeDriftSchedule }

// Func returns the cron runner computing the drift report.
func (f *forgeDrift) Func(ctx context.Context) func() {
	logger := log.FromContext(ctx).WithPrefix("jobs.forge_drift")
	b := backend.FromContext(ctx)
	return func() {
		if !f.running.CompareAndSwap(false, true) {
			logger.Debug("skipping forge drift report: previous run still active")
			return
		}
		defer f.running.Store(false)
		b.ForgeDriftSweep(ctx)
	}
}
