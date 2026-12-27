package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestRepoProject(t *testing.T) {
	storetest.RepoProject(t, mustOpen(t))
}
