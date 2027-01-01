package backend

import (
	"context"
	"slices"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Summarized CI states of a commit, as served in the pull request index.
// The empty state means the commit has no checks.
const (
	ForgeCIStateSuccess = "success"
	ForgeCIStateFailing = "failing"
	ForgeCIStatePending = "pending"
	// ForgeCIStateUnknown means the forge was not read yet or could not be.
	// It is never stored.
	ForgeCIStateUnknown = "unknown"
)

const (
	// forgeCIStateCacheSize bounds the summaries kept in memory.
	forgeCIStateCacheSize = 4096
	// forgeCIStateRefreshTimeout bounds one background read of the forge.
	forgeCIStateRefreshTimeout = 10 * time.Second
	// forgeCIStateConcurrency bounds the background reads running at once.
	forgeCIStateConcurrency = 4
	// forgeCIStateQueueSize bounds the commits waiting for a read. More are
	// dropped; the next lookup asks for them again.
	forgeCIStateQueueSize = 1024
	// forgeCIStateStoreTimeout bounds the store access of the cache.
	forgeCIStateStoreTimeout = 5 * time.Second
	// forgeCIStateRetention is how long an unchecked state stays stored.
	forgeCIStateRetention = 90 * 24 * time.Hour
)

// How long a summary counts as fresh, by state. Older ones are still served,
// and refreshed in the background. Finished states
// change only on a re-run; pending ones move on soon.
var forgeCIStateTTL = map[string]time.Duration{
	ForgeCIStateSuccess: 10 * time.Minute,
	ForgeCIStateFailing: 2 * time.Minute,
	ForgeCIStatePending: 30 * time.Second,
	"":                  2 * time.Minute,
}

// forgeCIStateErrorTTL is how long after a failed read the forge is not asked
// again, so a page of commits it refuses does not ask it on every view.
const forgeCIStateErrorTTL = time.Minute

// ForgeCIStateKey names a commit of a repository.
type ForgeCIStateKey struct {
	Repo string
	SHA  string
}

type forgeCIStateEntry struct {
	state   string
	expires time.Time
}

// forgeCIStates caches commit CI summaries read from the forge and queues
// their refreshes.
type forgeCIStates struct {
	once  sync.Once
	cache *lru.Cache[ForgeCIStateKey, forgeCIStateEntry]
	now   func() time.Time
	warm  sync.Once

	mu    sync.Mutex
	queue []ForgeCIStateKey
	// pending holds the queued and running refreshes. The value is true when
	// a running one must run again, because the forge changed meanwhile.
	pending map[ForgeCIStateKey]bool
	running map[ForgeCIStateKey]bool
	workers int
}

func (c *forgeCIStates) init() {
	c.once.Do(func() {
		c.cache, _ = lru.New[ForgeCIStateKey, forgeCIStateEntry](forgeCIStateCacheSize)
		c.pending = make(map[ForgeCIStateKey]bool)
		c.running = make(map[ForgeCIStateKey]bool)
		if c.now == nil {
			c.now = time.Now
		}
	})
}

// time returns the current time of the cache.
func (c *forgeCIStates) time() time.Time {
	c.init()
	return c.now()
}

// get returns the last known state of k, and whether it is still fresh.
func (c *forgeCIStates) get(k ForgeCIStateKey) (state string, fresh bool) {
	c.init()
	e, ok := c.cache.Get(k)
	if !ok {
		return ForgeCIStateUnknown, false
	}
	return e.state, c.now().Before(e.expires)
}

func (c *forgeCIStates) put(k ForgeCIStateKey, state string, ttl time.Duration) {
	c.init()
	c.cache.Add(k, forgeCIStateEntry{state: state, expires: c.now().Add(ttl)})
}

// enqueue queues a refresh of k and reports whether the caller must start a
// worker. changed means the forge is known to have changed, so a refresh that
// is already running is repeated.
func (c *forgeCIStates) enqueue(k ForgeCIStateKey, changed bool) bool {
	c.init()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.pending[k]; ok {
		if changed && c.running[k] {
			c.pending[k] = true
		}
		return false
	}
	if len(c.queue) >= forgeCIStateQueueSize {
		return false
	}
	c.pending[k] = false
	c.queue = append(c.queue, k)
	if c.workers >= forgeCIStateConcurrency {
		return false
	}
	c.workers++
	return true
}

// next returns the next commit to refresh. Without one, the worker is done.
func (c *forgeCIStates) next() (ForgeCIStateKey, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == 0 {
		c.workers--
		return ForgeCIStateKey{}, false
	}
	k := c.queue[0]
	c.queue = c.queue[1:]
	c.running[k] = true
	return k, true
}

// finish ends the refresh of k, queueing it again if the forge changed.
func (c *forgeCIStates) finish(k ForgeCIStateKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	again := c.pending[k]
	delete(c.running, k)
	if !again {
		delete(c.pending, k)
		return
	}
	c.pending[k] = false
	c.queue = append(c.queue, k)
}

// ciStateOf sums up check counts: failing when a check failed, else pending
// when one has not finished, else success when there are checks.
func ciStateOf(s ForgeCheckSummary) string {
	switch {
	case s.Failed > 0:
		return ForgeCIStateFailing
	case s.Pending > 0:
		return ForgeCIStatePending
	case s.Total > 0:
		return ForgeCIStateSuccess
	}
	return ""
}

// WarmForgeCIStates fills the cache with the stored states, once. Lookups do
// it too, so calling it at startup only saves the first one the work.
func (d *Backend) WarmForgeCIStates() {
	d.ciStates.init()
	d.ciStates.warm.Do(func() {
		ctx, cancel := context.WithTimeout(d.ctx, forgeCIStateStoreTimeout)
		defer cancel()
		if err := d.store.PruneForgeCIStates(ctx, d.ciStates.now().Add(-forgeCIStateRetention)); err != nil {
			d.logger.Warn("failed to prune stored CI states", "err", err)
		}
		states, err := d.store.ListForgeCIStates(ctx, forgeCIStateCacheSize)
		if err != nil {
			d.logger.Warn("failed to read stored CI states", "err", err)
			return
		}
		// Oldest first, so that the newest are evicted last. States read
		// from the forge meanwhile are newer.
		for _, st := range slices.Backward(states) {
			d.ciStates.cache.ContainsOrAdd(ForgeCIStateKey{Repo: st.Repo, SHA: st.SHA},
				forgeCIStateEntry{state: st.State, expires: st.CheckedAt.Add(forgeCIStateTTL[st.State])})
		}
	})
}

// rememberForgeChecks caches and stores the summary of a checks result, which
// was asked for at the given time.
func (d *Backend) rememberForgeChecks(repo string, res *ForgeChecksResult, asked time.Time) {
	state := ciStateOf(res.Summary)
	d.ciStates.put(ForgeCIStateKey{Repo: repo, SHA: res.SHA}, state, forgeCIStateTTL[state])
	ctx, cancel := context.WithTimeout(d.ctx, forgeCIStateStoreTimeout)
	defer cancel()
	err := d.store.PutForgeCIState(ctx, &domain.ForgeCIState{Repo: repo, SHA: res.SHA, State: state, CheckedAt: asked})
	if err != nil && d.ctx.Err() == nil {
		d.logger.Warn("failed to store CI state", "repo", repo, "sha", res.SHA, "err", err)
	}
}

// ForgeCIStates returns the last known CI state of each commit on its
// repository's upstream forge, mapped by key. It never waits for the forge:
// commits not read yet are ForgeCIStateUnknown, and those and outdated states
// are refreshed in the background for later lookups. Keys that do not name a
// commit are left out.
func (d *Backend) ForgeCIStates(keys []ForgeCIStateKey) map[ForgeCIStateKey]string {
	d.WarmForgeCIStates()
	out := make(map[ForgeCIStateKey]string, len(keys))
	for _, k := range keys {
		if _, ok := out[k]; ok || k.Repo == "" || !commitSHA.MatchString(k.SHA) {
			continue
		}
		state, fresh := d.ciStates.get(k)
		out[k] = state
		if !fresh {
			d.refreshForgeCIState(k, false)
		}
	}
	return out
}

// refreshForgeCIState queues a background read of a commit's CI state.
// changed means the forge is known to have changed.
func (d *Backend) refreshForgeCIState(k ForgeCIStateKey, changed bool) {
	if d.ciStates.enqueue(k, changed) {
		d.running.Go(func() {
			for {
				k, ok := d.ciStates.next()
				if !ok {
					return
				}
				d.readForgeCIState(k)
				d.ciStates.finish(k)
			}
		})
	}
}

// readForgeCIState reads a commit's CI state from the forge. If that fails,
// the last known state is kept and the forge left alone for a while.
func (d *Backend) readForgeCIState(k ForgeCIStateKey) {
	ctx, cancel := context.WithTimeout(d.ctx, forgeCIStateRefreshTimeout)
	defer cancel()
	asked := d.ciStates.now()
	checks, err := func() ([]domain.ForgeCheck, error) {
		_, ref, err := d.forgeRepo(ctx, k.Repo)
		if err != nil {
			return nil, err
		}
		ci, err := d.forgeCI(ref)
		if err != nil {
			return nil, err
		}
		return ci.ListChecks(ctx, ref, k.SHA)
	}()
	if err != nil {
		if d.ctx.Err() == nil {
			d.logger.Debug("forge CI state unavailable", "repo", k.Repo, "sha", k.SHA, "err", err)
			state, _ := d.ciStates.get(k)
			d.ciStates.put(k, state, forgeCIStateErrorTTL)
		}
		return
	}
	res := &ForgeChecksResult{SHA: k.SHA, Checks: checks}
	summarizeChecks(res)
	d.rememberForgeChecks(k.Repo, res, asked)
}
