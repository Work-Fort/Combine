package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestForgeCIReruns(t *testing.T) {
	storetest.ForgeCIReruns(t, mustOpen(t))
}
