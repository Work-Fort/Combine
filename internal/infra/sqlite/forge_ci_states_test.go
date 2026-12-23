package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestForgeCIStates(t *testing.T) {
	storetest.ForgeCIStates(t, mustOpen(t))
}
