package jobs

import (
	"context"
	"runtime"
	"sync/atomic"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sync"
)

func init() {
	Register("upstream-sync", &upstreamSync{})
}

type upstreamSync struct {
	running atomic.Bool
}

// Setting returns the key of the upstream sync schedule.
func (u *upstreamSync) Setting() string { return domain.SettingUpstreamSyncSchedule }

// Func returns the cron runner performing inbound-only sync for auto-tracked
// repos. It is the fallback of the sync that follows a new upstream release:
// it brings branch updates and releases the event poller missed, including in
// repositories without upstream events.
func (u *upstreamSync) Func(ctx context.Context) func() {
	logger := log.FromContext(ctx).WithPrefix("jobs.upstream_sync")
	b := backend.FromContext(ctx)

	return func() {
		if !u.running.CompareAndSwap(false, true) {
			logger.Debug("skipping upstream sync sweep: previous run still active")
			return
		}
		defer u.running.Store(false)

		repos, err := b.Repositories(ctx)
		if err != nil {
			logger.Error("error listing repositories for upstream sync", "err", err)
			return
		}

		wq := sync.NewWorkPool(ctx, runtime.GOMAXPROCS(0),
			sync.WithWorkPoolLogger(logger.Errorf),
		)

		for _, repo := range repos {
			if repo.UpstreamURL == "" || repo.UpstreamSyncMode != domain.UpstreamSyncAuto {
				continue
			}
			name := repo.Name
			wq.Add(name, func() {
				// Logs, counts and records its own failures; a failed
				// repository is retried by the next sweep.
				b.AutoSyncUpstream(ctx, name, backend.AutoSyncSchedule)
			})
		}

		wq.Run()
	}
}
