package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestMergeCeiling(t *testing.T) {
	storetest.MergeCeiling(t, mustOpen(t))
}
