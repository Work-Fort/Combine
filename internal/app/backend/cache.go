package backend

import (
	"sync"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// TODO: implement a caching interface.
type cache struct {
	b     *Backend
	repos *lru.Cache[string, *domain.Repo]

	mu      sync.Mutex
	version uint64 // counts deletions
}

func newCache(b *Backend, size int) *cache {
	if size <= 0 {
		size = 1
	}
	c := &cache{b: b}
	cache, _ := lru.New[string, *domain.Repo](size)
	c.repos = cache
	return c
}

func (c *cache) Get(repo string) (*domain.Repo, bool) {
	return c.repos.Get(repo)
}

// Version is taken before reading from the database and passed to Set.
func (c *cache) Version() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.version
}

// Set stores what was read since version, unless something was deleted in the
// meantime: the record may then be from before that change.
func (c *cache) Set(version uint64, repo string, r *domain.Repo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.version == version {
		c.repos.Add(repo, r)
	}
}

// Delete must run after the change it belongs to was saved.
func (c *cache) Delete(repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.version++
	c.repos.Remove(repo)
}

func (c *cache) Len() int {
	return c.repos.Len()
}
