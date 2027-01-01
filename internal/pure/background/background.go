// Package background keeps track of goroutines, so that what they use can be closed
// after them.
package background

import "sync"

// Group is a set of goroutines. Unlike a sync.WaitGroup it can be waited for while
// others still try to start goroutines: those are refused. The zero value is ready.
type Group struct {
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// Go runs fn in a goroutine, unless Wait was called, and reports whether it does.
func (g *Group) Go(fn func()) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.wg.Go(fn)
	return true
}

// Wait refuses new goroutines and waits for the running ones.
func (g *Group) Wait() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
	g.wg.Wait()
}
