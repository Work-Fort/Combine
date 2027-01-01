package background

import (
	"sync/atomic"
	"testing"
)

func TestGroup(t *testing.T) {
	var g Group
	var ended atomic.Bool
	release := make(chan struct{})
	if !g.Go(func() { <-release; ended.Store(true) }) {
		t.Fatal("a new group refused a goroutine")
	}
	close(release)
	g.Wait()
	if !ended.Load() {
		t.Error("Wait returned before the goroutine ended")
	}
	if g.Go(func() { t.Error("ran after Wait") }) {
		t.Error("a goroutine was accepted after Wait")
	}
	g.Wait()
}
