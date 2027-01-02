package objectgit

import (
	"container/list"
	"context"
	"sync"
)

// A memoryPool counts the memory that requests use. Unlike a usual semaphore it lets a
// request that runs already have more before those that wait: otherwise one that waits
// for much would stop all others from finishing.
type memoryPool struct {
	mu        sync.Mutex
	max, used int64
	waiting   list.List // of *memoryWaiter, first come first served
}

type memoryWaiter struct {
	n     int64
	ready chan struct{}
}

func (m *memoryPool) acquire(ctx context.Context, n int64) error {
	m.mu.Lock()
	if m.waiting.Len() == 0 && m.used+n <= m.max {
		m.used += n
		m.mu.Unlock()
		return nil
	}
	w := &memoryWaiter{n, make(chan struct{})}
	el := m.waiting.PushBack(w)
	m.mu.Unlock()

	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	select {
	case <-w.ready: // in the meantime
		m.used -= n
	default:
		m.waiting.Remove(el)
	}
	m.wake()
	return ctx.Err()
}

func (m *memoryPool) tryAcquire(n int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.used+n > m.max {
		return false
	}
	m.used += n
	return true
}

func (m *memoryPool) release(n int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.used -= n
	m.wake()
}

func (m *memoryPool) wake() {
	for el := m.waiting.Front(); el != nil; el = m.waiting.Front() {
		w := el.Value.(*memoryWaiter)
		if m.used+w.n > m.max {
			return
		}
		m.used += w.n
		m.waiting.Remove(el)
		close(w.ready)
	}
}
