package jobs

import (
	"context"
	"runtime"
	"sync/atomic"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sync"
)

func init() {
	Register("upstream-sync", &upstreamSync{})
}

type upstreamSync struct {
	running atomic.Bool
}

// Spec returns the configured cron expression for background selective inbound sync.
func (u *upstreamSync) Spec(ctx context.Context) string {
	cfg := config.FromContext(ctx)
	if cfg != nil && cfg.Jobs.UpstreamSync != "" {
		return cfg.Jobs.UpstreamSync
	}
	return "disabled"
}

// Func returns the cron runner performing inbound-only sync for auto-tracked repos.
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
				if _, err := b.SyncUpstream(ctx, name, backend.SyncOptions{}); err != nil {
					logger.Error("upstream inbound sync failed", "repo", name, "err", err)
				}
			})
		}

		wq.Run()
	}
}
