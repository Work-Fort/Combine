package sqlite

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

func TestProvisioning(t *testing.T) {
	storetest.Provisioning(t, mustOpen(t))
	storetest.Imports(t, mustOpen(t))
	storetest.ForgeGrants(t, mustOpen(t))
	storetest.WorkflowActions(t, mustOpen(t))
	storetest.BuildReceipts(t, mustOpen(t))
	storetest.RevisionTransfers(t, mustOpen(t))
	storetest.ImportSources(t, mustOpen(t))
	storetest.Contributions(t, mustOpen(t))
	storetest.Identities(t, mustOpen(t))
}
