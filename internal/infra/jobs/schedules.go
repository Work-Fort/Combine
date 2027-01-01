package jobs

import (
	"context"
	"strings"
	"sync"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/settings"
)

// Schedules keeps the registered jobs running at the times their settings say.
type Schedules struct {
	ctx      context.Context
	sched    Scheduler
	settings *settings.Service
	logger   *log.Logger
	runners  map[string]Runner

	mu     sync.Mutex
	active map[string]scheduled
}

// Scheduler runs functions at the times of a cron schedule.
type Scheduler interface {
	AddFunc(spec string, fn func()) (int, error)
	Remove(id int)
}

type scheduled struct {
	id   int // 0 if the job is disabled
	spec string
}

// NewSchedules returns Schedules that run the jobs with ctx.
func NewSchedules(ctx context.Context, sched Scheduler) *Schedules {
	return &Schedules{
		ctx:      ctx,
		sched:    sched,
		settings: backend.FromContext(ctx).Settings(),
		logger:   log.FromContext(ctx).WithPrefix("jobs"),
		runners:  newRunners(),
		active:   make(map[string]scheduled),
	}
}

// Apply reschedules the jobs whose schedule changed. A running job finishes.
// If a schedule cannot be used, the job keeps its current one.
func (s *Schedules) Apply() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, job := range s.runners {
		spec, err := s.settings.Usable(s.ctx, job.Setting())
		if err != nil {
			s.logger.Error("error reading job schedule", "job", name, "err", err)
			continue
		}
		spec = strings.TrimSpace(spec)
		cur, known := s.active[name]
		if known && cur.spec == spec {
			continue
		}
		next := scheduled{spec: spec}
		if !settings.ScheduleDisabled(spec) {
			if next.id, err = s.sched.AddFunc(spec, job.Func(s.ctx)); err != nil {
				s.logger.Warn("error adding cron job", "job", name, "schedule", spec, "err", err)
				continue
			}
		}
		if cur.id != 0 {
			s.sched.Remove(cur.id)
		}
		s.active[name] = next
		if known {
			s.logger.Info("job rescheduled", "job", name, "schedule", spec)
		}
	}
}
