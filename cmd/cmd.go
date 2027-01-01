package cmd

import (
	"fmt"

	"charm.land/log/v2"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/runtime"
)

// ChainedInitBackendContext chains the root command's PersistentPreRunE
// (which loads config) with backend initialization. Use this as
// PersistentPreRunE on subcommands that override the root's hook.
func ChainedInitBackendContext(c *cobra.Command, args []string) error {
	// Walk up to root and invoke its PersistentPreRunE to load config.
	root := c.Root()
	if root != nil && root.PersistentPreRunE != nil {
		if err := root.PersistentPreRunE(c, args); err != nil {
			return err
		}
	}
	return InitBackendContext(c, args)
}

// InitBackendContext initializes the backend context.
func InitBackendContext(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx)
	ctx, err := runtime.WithBackend(ctx, cfg, logger)
	if err != nil {
		return err
	}
	cmd.SetContext(ctx)
	return nil
}

// CloseStoreContext closes the store context.
func CloseStoreContext(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	store := domain.StoreFromContext(ctx)
	if store != nil {
		if err := store.Close(); err != nil {
			return fmt.Errorf("close store: %w", err)
		}
	}

	return nil
}
