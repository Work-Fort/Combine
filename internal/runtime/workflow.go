package runtime

import (
	"context"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/workflow"
	"github.com/Work-Fort/Combine/internal/domain"
)

// newWorkflowActions connects what a service does for work items. What it starts ends
// with ctx.
func newWorkflowActions(ctx context.Context, store domain.Store, gate *delegation.Gate, people *grants.Service, be *backend.Backend) (*workflow.Service, error) {
	s := workflow.New(ctx, workflow.Config{Store: store, Gate: gate, Grants: people, Backend: be})
	return s, s.Recover(ctx)
}
