package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestForgeDesired(t *testing.T) {
	storetest.ForgeDesired(t, mustOpen(t))
}
