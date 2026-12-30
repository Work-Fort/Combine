package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestSetupGrants(t *testing.T) { storetest.SetupGrants(t, mustOpen(t)) }
