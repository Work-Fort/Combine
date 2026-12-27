package jobs

import (
	"context"
	"strconv"
	"sync/atomic"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sync"
)

var (
	maintenanceRunsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "maintenance_runs_total",
		Help:      "Total repository runs executed by background git maintenance",
	}, []string{"result"})

	maintenanceDurationSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "maintenance_duration_seconds",
		Help:      "Duration in seconds of per-repository git maintenance runs",
		Buckets:   prometheus.DefBuckets,
	})

	maintenanceInProgress = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: "combine",
		Subsystem: "git",
		Name:      "maintenance_in_progress",
		Help:      "Number of background git maintenance sweeps currently running",
	})
)

func init() {
	Register("git-maintenance", &gitMaintenance{})
}

type gitMaintenance struct {
	running atomic.Bool
}

// Setting returns the key of the maintenance schedule.
func (m *gitMaintenance) Setting() string { return domain.SettingGitMaintenanceSchedule }

// Func returns the cron runner for decoupled background Git maintenance.
func (m *gitMaintenance) Func(ctx context.Context) func() {
	logger := log.FromContext(ctx).WithPrefix("jobs.maintenance")
	b := backend.FromContext(ctx)

	return func() {
		if !m.running.CompareAndSwap(false, true) {
			logger.Debug("skipping git maintenance sweep: previous run still active")
			maintenanceRunsTotal.WithLabelValues("skipped").Inc()
			return
		}
		defer m.running.Store(false)

		maintenanceInProgress.Inc()
		defer maintenanceInProgress.Dec()

		repos, err := b.Repositories(ctx)
		if err != nil {
			logger.Error("error listing repositories for maintenance", "err", err)
			maintenanceRunsTotal.WithLabelValues("error").Inc()
			return
		}

		// Read for each sweep, so a change applies from the next one.
		rawWorkers, err := b.Settings().Usable(ctx, domain.SettingGitMaintenanceWorkers)
		if err != nil {
			logger.Error("error reading maintenance workers", "err", err)
			maintenanceRunsTotal.WithLabelValues("error").Inc()
			return
		}
		workers, err := strconv.Atoi(rawWorkers)
		if err != nil {
			logger.Error("invalid maintenance workers", "err", err)
			maintenanceRunsTotal.WithLabelValues("error").Inc()
			return
		}

		wq := sync.NewWorkPool(ctx, workers,
			sync.WithWorkPoolLogger(logger.Errorf),
		)

		for _, repo := range repos {
			r, err := b.OpenRepo(repo.Name)
			if err != nil {
				logger.Error("error opening repository for maintenance", "repo", repo.Name, "err", err)
				maintenanceRunsTotal.WithLabelValues("error").Inc()
				continue
			}

			name := repo.Name
			wq.Add(name, func() {
				start := time.Now()
				err := r.Maintain(ctx)
				maintenanceDurationSeconds.Observe(time.Since(start).Seconds())
				if err != nil {
					logger.Error("git maintenance failed", "repo", name, "err", err)
					maintenanceRunsTotal.WithLabelValues("error").Inc()
					return
				}
				maintenanceRunsTotal.WithLabelValues("success").Inc()
			})
		}

		wq.Run()
	}
}
