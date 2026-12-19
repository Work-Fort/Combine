package backend

import (
	"context"
	"errors"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Summarized CI states of a commit, as served in the pull request index.
// The empty state means unknown: no checks, no GitHub upstream, or the
// forge could not be read.
const (
	ForgeCIStateSuccess = "success"
	ForgeCIStateFailing = "failing"
	ForgeCIStatePending = "pending"
)

const (
	// forgeCIStateCacheSize bounds the summaries kept in memory.
	forgeCIStateCacheSize = 4096
	// forgeCIStateBatchTimeout bounds one batch lookup; commits not read
	// in time are left unknown and asked again on the next lookup.
	forgeCIStateBatchTimeout = 10 * time.Second
	// forgeCIStateConcurrency bounds the forge requests of one batch.
	forgeCIStateConcurrency = 4
)

// How long a summary is served from the cache, by state. Finished states
// change only on a re-run; pending ones move on soon.
var forgeCIStateTTL = map[string]time.Duration{
	ForgeCIStateSuccess: 10 * time.Minute,
	ForgeCIStateFailing: 2 * time.Minute,
	ForgeCIStatePending: 30 * time.Second,
	"":                  2 * time.Minute,
}

// forgeCIStateErrorTTL is how long a failed read is remembered, so a page of
// commits the forge refuses does not ask it again on every view.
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

// forgeCIStates caches commit CI summaries read from the forge.
type forgeCIStates struct {
	once  sync.Once
	cache *lru.Cache[ForgeCIStateKey, forgeCIStateEntry]
	now   func() time.Time
}

func (c *forgeCIStates) init() {
	c.once.Do(func() {
		c.cache, _ = lru.New[ForgeCIStateKey, forgeCIStateEntry](forgeCIStateCacheSize)
		if c.now == nil {
			c.now = time.Now
		}
	})
}

func (c *forgeCIStates) get(k ForgeCIStateKey) (string, bool) {
	c.init()
	e, ok := c.cache.Get(k)
	if !ok || !c.now().Before(e.expires) {
		return "", false
	}
	return e.state, true
}

func (c *forgeCIStates) put(k ForgeCIStateKey, state string, ttl time.Duration) {
	c.init()
	c.cache.Add(k, forgeCIStateEntry{state: state, expires: c.now().Add(ttl)})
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

// rememberForgeChecks caches the summary of a checks result.
func (d *Backend) rememberForgeChecks(repo string, res *ForgeChecksResult) {
	state := ciStateOf(res.Summary)
	d.ciStates.put(ForgeCIStateKey{Repo: repo, SHA: res.SHA}, state, forgeCIStateTTL[state])
}

// ForgeCIStates returns the summarized CI state of each commit on its
// repository's upstream forge, mapped by key. Summaries are served from a
// cache; the forge is asked only for commits missing from it, a few at a
// time and within a short deadline. Commits whose state is unknown are left
// out. Errors are not returned: an unreadable forge just leaves states out.
func (d *Backend) ForgeCIStates(ctx context.Context, keys []ForgeCIStateKey) map[ForgeCIStateKey]string {
	out := make(map[ForgeCIStateKey]string, len(keys))
	var missing []ForgeCIStateKey
	seen := make(map[ForgeCIStateKey]bool, len(keys))
	for _, k := range keys {
		if seen[k] || k.Repo == "" || !commitSHA.MatchString(k.SHA) {
			continue
		}
		seen[k] = true
		if state, ok := d.ciStates.get(k); ok {
			if state != "" {
				out[k] = state
			}
			continue
		}
		missing = append(missing, k)
	}
	if len(missing) == 0 {
		return out
	}
	ci, err := d.forgeCI()
	if err != nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, forgeCIStateBatchTimeout)
	defer cancel()

	// One store read per repository.
	refs := map[string]*domain.ForgeRepoRef{}
	for _, k := range missing {
		if _, ok := refs[k.Repo]; ok {
			continue
		}
		refs[k.Repo] = nil
		if _, ref, err := d.forgeRepo(ctx, k.Repo); err == nil {
			refs[k.Repo] = &ref
		}
	}

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, forgeCIStateConcurrency)
	)
	for _, k := range missing {
		ref := refs[k.Repo]
		if ref == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			checks, err := ci.ListChecks(ctx, *ref, k.SHA)
			if err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					d.logger.Debug("forge CI state unavailable", "repo", k.Repo, "sha", k.SHA, "err", err)
					d.ciStates.put(k, "", forgeCIStateErrorTTL)
				}
				return
			}
			res := &ForgeChecksResult{SHA: k.SHA, Checks: checks}
			summarizeChecks(res)
			d.rememberForgeChecks(k.Repo, res)
			if state := ciStateOf(res.Summary); state != "" {
				mu.Lock()
				out[k] = state
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out
}
