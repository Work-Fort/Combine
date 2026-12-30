package postgres

import (
	"os"
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/storetest"
)

// Set COMBINE_TEST_POSTGRES_DSN to a disposable database to run.
func TestProvisioning(t *testing.T) {
	dsn := os.Getenv("COMBINE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	storetest.Provisioning(t, s)
	storetest.Imports(t, s)
	storetest.ForgeGrants(t, s)
	storetest.WorkflowActions(t, s)
	storetest.BuildReceipts(t, s)
	storetest.RevisionTransfers(t, s)
	storetest.ImportSources(t, s)
	storetest.Contributions(t, s)
	storetest.Identities(t, s)
}
