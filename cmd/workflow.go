package cmd

import (
	"context"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/workflow"
	"github.com/Work-Fort/Combine/internal/domain"
)

// newWorkflowActions connects what a service does for work items. It also returns what
// starts its work in the background, which in turn returns what stops all of it.
func newWorkflowActions(ctx context.Context, store domain.Store, gate *delegation.Gate, people *grants.Service, be *backend.Backend) (*workflow.Service, func() func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	s := workflow.New(ctx, workflow.Config{Store: store, Gate: gate, Grants: people, Backend: be})
	if err := s.Recover(ctx); err != nil {
		cancel()
		return nil, nil, err
	}
	return s, func() func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.Watch(ctx)
		}()
		return func() {
			cancel()
			<-done
		}
	}, nil
}
