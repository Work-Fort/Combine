package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestLFSUsage(t *testing.T) {
	storetest.LFSUsage(t, mustOpen(t))
}
