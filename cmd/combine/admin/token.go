package admin

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
)

func newTokenCmd() *cobra.Command {
	tokenCmd := &cobra.Command{
		Use:                "token",
		Short:              "Manage scoped cbk_ API tokens",
		PersistentPreRunE:  cmd.ChainedInitBackendContext,
		PersistentPostRunE: cmd.CloseStoreContext,
	}

	var createUsername, createName string
	var createScopes []string
	var createExpiresIn time.Duration
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a scoped cbk_ API token for an identity",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			store := domain.StoreFromContext(ctx)
			username := strings.TrimSpace(createUsername)
			name := strings.TrimSpace(createName)
			if username == "" || name == "" {
				return fmt.Errorf("--username and --name are required")
			}

			ident, err := store.GetIdentityByUsername(ctx, username)
			if errors.Is(err, domain.ErrIdentityNotFound) {
				// Creating it would rename an identity with this ID.
				ident, err = store.GetIdentityByID(ctx, username)
			}
			if err != nil {
				if !errors.Is(err, domain.ErrIdentityNotFound) {
					return fmt.Errorf("lookup identity %q: %w", username, err)
				}
				ident, err = store.UpsertIdentity(ctx, username, username, username, domain.IdentityTypeUser)
				if err != nil {
					return fmt.Errorf("create identity %q: %w", username, err)
				}
			}

			plaintext, prefix, hashHex, err := auth.GenerateAPIKey()
			if err != nil {
				return err
			}
			var expiresAt *time.Time
			if createExpiresIn > 0 {
				exp := time.Now().UTC().Add(createExpiresIn)
				expiresAt = &exp
			}

			created, err := store.CreateAPIKey(ctx, &domain.APIKey{
				IdentityID: ident.ID,
				Name:       name,
				KeyPrefix:  prefix,
				KeyHash:    hashHex,
				Scopes:     createScopes,
				ExpiresAt:  expiresAt,
			})
			if err != nil {
				return fmt.Errorf("store api key: %w", err)
			}

			fmt.Fprintf(c.OutOrStdout(), "id=%d prefix=%s token=%s\n", created.ID, created.KeyPrefix, plaintext)
			return nil
		},
	}
	createCmd.Flags().StringVar(&createUsername, "username", "", "Target identity username")
	createCmd.Flags().StringVar(&createName, "name", "", "Token label")
	createCmd.Flags().StringSliceVar(&createScopes, "scopes", nil, "Optional token scopes")
	createCmd.Flags().DurationVar(&createExpiresIn, "expires-in", 0, "Optional token TTL (e.g. 720h)")

	var listUsername string
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List cbk_ API tokens for an identity",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			store := domain.StoreFromContext(ctx)
			ident, err := store.GetIdentityByUsername(ctx, strings.TrimSpace(listUsername))
			if err != nil {
				return err
			}
			keys, err := store.ListAPIKeysByIdentity(ctx, ident.ID)
			if err != nil {
				return err
			}
			for _, k := range keys {
				status := "active"
				if k.RevokedAt != nil {
					status = "revoked"
				}
				fmt.Fprintf(c.OutOrStdout(), "%d\t%s\t%s\t%s\tscopes=%v\n", k.ID, k.KeyPrefix, k.Name, status, k.Scopes)
			}
			return nil
		},
	}
	listCmd.Flags().StringVar(&listUsername, "username", "", "Target identity username")

	var revokeUsername string
	var revokeID int64
	revokeCmd := &cobra.Command{
		Use:   "revoke",
		Short: "Revoke a cbk_ API token",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			store := domain.StoreFromContext(ctx)
			ident, err := store.GetIdentityByUsername(ctx, strings.TrimSpace(revokeUsername))
			if err != nil {
				return err
			}
			if err := store.RevokeAPIKey(ctx, ident.ID, revokeID); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "revoked token %d\n", revokeID)
			return nil
		},
	}
	revokeCmd.Flags().StringVar(&revokeUsername, "username", "", "Target identity username")
	revokeCmd.Flags().Int64Var(&revokeID, "id", 0, "Token ID to revoke")

	tokenCmd.AddCommand(createCmd, listCmd, revokeCmd)
	return tokenCmd
}
