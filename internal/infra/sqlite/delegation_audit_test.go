package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestDelegationAudit(t *testing.T) {
	storetest.DelegationAudit(t, mustOpen(t))
}
