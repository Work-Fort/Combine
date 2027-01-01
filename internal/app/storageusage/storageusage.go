// Package storageusage counts what Combine stores: Git repositories with their LFS
// objects, web bundles and app state. The contract is common/v1/storage_usage.proto in Proto.
//
// The count doesn't depend on who asks. Report makes the answer for one caller
// from it, and is the only place that decides what that caller learns.
package storageusage

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/background"
)

const (
	// freshFor is how long a count is used again. Counting reads the folders of all
	// repositories.
	freshFor = 30 * time.Second
	// staleAfter is the age from which a count is reported as stale. Counts get this
	// old only if newer ones fail or take very long.
	staleAfter = 15 * time.Minute
	// patience is how long a request waits for a count, less than its reader does.
	patience = 8 * time.Second
	// countTimeout ends a count that hangs.
	countTimeout = 10 * time.Minute
	// readers is how many repositories are read at the same time.
	readers = 8
)

// Store is what the service reads from the database.
type Store interface {
	ListRepos(ctx context.Context) ([]*domain.Repo, error)
	LFSUsage(ctx context.Context) (map[int64]int64, error)
	EachWebBundleObjectUse(ctx context.Context, keep int, now time.Time, fn func(domain.WebBundleObjectUse) error) error
}

// Sizer measures Git repositories; domain.GitRepositories is one.
type Sizer interface {
	Size(ctx context.Context, name string) (int64, error)
}

// Service counts what is stored.
type Service struct {
	ctx    context.Context
	store  Store
	repos  Sizer
	keep   func(ctx context.Context) (int, error)
	logger *log.Logger
	now    func() time.Time
	wait   time.Duration
	tokens tokens
	// appState is nil if app state is off.
	appState AppState

	mu   sync.Mutex
	last *count
	run  *run

	counting background.Group
}

// Wait waits for a count in progress. The context of New must have ended.
func (s *Service) Wait() { s.counting.Wait() }

// run is a count in progress. err is set before done is closed.
type run struct {
	done chan struct{}
	err  error
}

// New returns a Service whose counts end with ctx. keep returns how many never
// promoted builds of each app the cleanup of web bundles keeps.
func New(ctx context.Context, store Store, repos Sizer, keep func(ctx context.Context) (int, error), logger *log.Logger) *Service {
	return &Service{
		ctx: ctx, store: store, repos: repos, keep: keep, logger: logger, now: time.Now, wait: patience, tokens: newTokens(),
	}
}

// count is everything stored at one time.
type count struct {
	asOf    time.Time
	repos   []repo
	objects []objects
	// pending is the size of web bundle files that nothing uses.
	pending int64
	// cleanupUnknown is set if it can't be told what the cleanup would remove.
	cleanupUnknown bool
	// appState is nil if app state is off.
	appState *appStateCount
}

type repo struct {
	id int64
	// size includes the LFS objects. It is nil if the repository couldn't be read.
	size *int64
}

// App is an app with web bundles.
type App struct{ ProjectID, ID string }

// objects are all web bundle files that the same apps use in the same way.
type objects struct {
	users []user
	size  int64
}

type user struct {
	app  App
	kept bool
}

// latest returns a fresh count, or the last one if a new one takes too long or
// fails. It returns nil if the first one hasn't finished.
func (s *Service) latest(ctx context.Context) (*count, error) {
	s.mu.Lock()
	last := s.last
	if last != nil && s.now().Sub(last.asOf) < freshFor {
		s.mu.Unlock()
		return last, nil
	}
	if s.run == nil {
		r := &run{done: make(chan struct{})}
		if !s.counting.Go(func() { s.refresh(r) }) {
			s.mu.Unlock()
			return last, context.Cause(s.ctx)
		}
		s.run = r
	}
	r := s.run
	s.mu.Unlock()

	timer := time.NewTimer(s.wait)
	defer timer.Stop()
	select {
	case <-r.done:
	case <-timer.C:
		return last, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if r.err != nil {
		if last != nil {
			return last, nil
		}
		return nil, r.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last, nil
}

func (s *Service) refresh(r *run) {
	ctx, cancel := context.WithTimeout(s.ctx, countTimeout)
	defer cancel()
	c, err := s.count(ctx)
	if err != nil {
		s.logger.Error("failed to count storage usage", "err", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.last = c
	}
	s.run, r.err = nil, err
	close(r.done)
}

func (s *Service) count(ctx context.Context) (*count, error) {
	c := &count{asOf: s.now()}
	if err := s.countRepos(ctx, c); err != nil {
		return nil, err
	}
	s.countAppState(ctx, c)
	keep, err := s.keep(ctx)
	if err != nil {
		s.logger.Warn("can't tell what the cleanup of web bundles would remove", "err", err)
		keep, c.cleanupUnknown = math.MaxInt32, true
	}
	return c, s.countBundles(ctx, c, keep)
}

func (s *Service) countRepos(ctx context.Context, c *count) error {
	repos, err := s.store.ListRepos(ctx)
	if err != nil {
		return fmt.Errorf("list repositories: %w", err)
	}
	lfs, err := s.store.LFSUsage(ctx)
	if err != nil {
		return err
	}
	c.repos = make([]repo, len(repos))
	var wg sync.WaitGroup
	slots := make(chan struct{}, readers)
	for i, r := range repos {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			c.repos[i].id = r.ID
			size, err := s.repos.Size(ctx, r.Name)
			if err != nil {
				if ctx.Err() == nil {
					s.logger.Warn("can't read the size of a repository", "repo", r.Name, "err", err)
				}
				return
			}
			size += lfs[r.ID]
			c.repos[i].size = &size
		})
	}
	wg.Wait()
	return ctx.Err()
}

func (s *Service) countBundles(ctx context.Context, c *count, keep int) error {
	var (
		object domain.WebBundleObjectUse // the one that users use
		users  []user
		groups = make(map[string]int) // index in c.objects
	)
	add := func() {
		if len(users) == 0 {
			return
		}
		var key string
		for _, u := range users {
			key += fmt.Sprintf("%q %q %t ", u.app.ProjectID, u.app.ID, u.kept)
		}
		i, ok := groups[key]
		if !ok {
			i = len(c.objects)
			groups[key] = i
			c.objects = append(c.objects, objects{users: slices.Clone(users)})
		}
		c.objects[i].size += object.Size
		users = users[:0]
	}
	err := s.store.EachWebBundleObjectUse(ctx, keep, c.asOf, func(u domain.WebBundleObjectUse) error {
		if u.ProjectID != object.ProjectID || u.SHA256 != object.SHA256 {
			add()
			object = u
		}
		if u.AppID == "" {
			c.pending += u.Size
			return nil
		}
		users = append(users, user{App{u.ProjectID, u.AppID}, u.Kept})
		return nil
	})
	add()
	return err
}

// cleanable returns the size of the files that only app uses, and only for builds
// that the cleanup would remove.
func (c *count) cleanable(app App) int64 {
	var n int64
	for _, o := range c.objects {
		if len(o.users) == 1 && o.users[0] == (user{app, false}) {
			n += o.size
		}
	}
	return n
}

// apps returns the size of the files that each app uses.
func (c *count) apps() map[App]int64 {
	sizes := make(map[App]int64)
	for _, o := range c.objects {
		for _, u := range o.users {
			sizes[u.app] += o.size
		}
	}
	return sizes
}

func anyKept(users []user) bool {
	return slices.ContainsFunc(users, func(u user) bool { return u.kept })
}
