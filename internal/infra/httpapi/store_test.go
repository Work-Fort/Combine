package web

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/teststore"
)

// openTestStore opens a new store.
func openTestStore(t *testing.T) domain.Store {
	t.Helper()
	return teststore.Open(t)
}

// openFileStore opens the store in dir, which is new if there is none.
func openFileStore(t *testing.T, dir string) domain.Store {
	t.Helper()
	return teststore.OpenDir(t, dir)
}
