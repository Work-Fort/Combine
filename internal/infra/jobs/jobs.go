package jobs

import (
	"context"
	"sync"
)

// Runner is a job runner.
type Runner interface {
	// Setting is the key of the setting that holds the cron schedule.
	Setting() string
	Func(context.Context) func()
}

var (
	mtx  sync.Mutex
	jobs = make(map[string]func() Runner)
)

// Register registers a job. create is called once for each server in the process, so
// that they share no state.
func Register(name string, create func() Runner) {
	mtx.Lock()
	defer mtx.Unlock()
	jobs[name] = create
}

// newRunners creates all registered jobs, by name.
func newRunners() map[string]Runner {
	mtx.Lock()
	defer mtx.Unlock()
	out := make(map[string]Runner, len(jobs))
	for name, create := range jobs {
		out[name] = create()
	}
	return out
}
