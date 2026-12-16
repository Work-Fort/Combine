package jobs

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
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
			repoPath := r.Path
			wq.Add(name, func() {
				start := time.Now()
				err := RunRepoMaintenance(ctx, repoPath)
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

// RunRepoMaintenance performs non-blocking incremental Git housekeeping on a bare
// repository: correction of stored pack reuse config, commit-graph chains,
// loose-objects, ref compaction (including reftables), geometric
// incremental-repack, and multi-pack-index + reachability bitmaps whenever
// packfiles and refs exist.
func RunRepoMaintenance(ctx context.Context, repoPath string) error {
	if err := git.DisableMultiPackReuse(ctx, repoPath); err != nil {
		return err
	}

	// Skip --task=incremental-repack when no packfiles exist yet, since Git's
	// multi-pack-index inside incremental-repack errors on empty pack dirs.
	maintCmd := exec.CommandContext(ctx, "git",
		"-c", "maintenance.auto=false",
		"maintenance", "run",
		"--task=commit-graph",
		"--task=loose-objects",
		"--task=pack-refs",
	)
	maintCmd.Dir = repoPath
	maintCmd.Env = append(maintCmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := maintCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git maintenance run: %w: %s", err, strings.TrimSpace(string(out)))
	}

	packs, err := filepath.Glob(filepath.Join(repoPath, "objects", "pack", "*.pack"))
	if err != nil {
		return fmt.Errorf("glob packfiles: %w", err)
	}
	if len(packs) == 0 {
		return nil
	}

	repackCmd := exec.CommandContext(ctx, "git",
		"-c", "maintenance.auto=false",
		"maintenance", "run",
		"--task=incremental-repack",
	)
	repackCmd.Dir = repoPath
	repackCmd.Env = append(repackCmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := repackCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git maintenance incremental-repack: %w: %s", err, strings.TrimSpace(string(out)))
	}

	refsCmd := exec.CommandContext(ctx, "git", "show-ref")
	refsCmd.Dir = repoPath
	refsCmd.Env = append(refsCmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	refsOut, _ := refsCmd.CombinedOutput()
	if strings.TrimSpace(string(refsOut)) == "" {
		return nil
	}

	midxCmd := exec.CommandContext(ctx, "git",
		"-c", "pack.writeBitmapHashCache=true",
		"-c", "pack.writeBitmapLookupTable=true",
		"multi-pack-index", "write", "--bitmap",
	)
	midxCmd.Dir = repoPath
	midxCmd.Env = append(midxCmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := midxCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git multi-pack-index write --bitmap: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return nil
}
