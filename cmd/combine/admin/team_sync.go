package admin

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/domain"
)

func newTeamSyncCmd() *cobra.Command {
	var interval, staleAfter time.Duration

	c := &cobra.Command{
		Use:                "team-sync",
		Short:              "Show or change the Hive team sync settings",
		Long:               "Show or change the server-wide Hive team sync settings. They are stored in the database; a running daemon applies them after the current interval.",
		Args:               cobra.NoArgs,
		PersistentPreRunE:  cmd.ChainedInitBackendContext,
		PersistentPostRunE: cmd.CloseStoreContext,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			store := domain.StoreFromContext(ctx)
			s, err := domain.LoadTeamSyncSettings(ctx, store)
			if err != nil {
				return err
			}
			setInterval, setStale := c.Flags().Changed("interval"), c.Flags().Changed("stale-after")
			if setInterval {
				s.Interval = interval
			}
			if setStale {
				s.StaleAfter = staleAfter
			}
			if setInterval || setStale {
				if err := s.Validate(); err != nil {
					return err
				}
				if err := store.Transaction(ctx, func(tx domain.Store) error {
					if err := tx.SetSetting(ctx, domain.SettingHiveSyncInterval, s.Interval.String()); err != nil {
						return err
					}
					return tx.SetSetting(ctx, domain.SettingHiveTeamStaleAfter, s.StaleAfter.String())
				}); err != nil {
					return fmt.Errorf("save team sync settings: %w", err)
				}
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "interval=%s stale_after=%s\n", s.Interval, s.StaleAfter)
			return err
		},
	}
	c.Flags().DurationVar(&interval, "interval", 0, fmt.Sprintf("How often to check Hive (%s to %s)", domain.MinHiveSyncInterval, domain.MaxHiveSyncInterval))
	c.Flags().DurationVar(&staleAfter, "stale-after", 0, fmt.Sprintf("How long team grants outlive the last successful check (%s to %s)", domain.MinHiveTeamStaleAfter, domain.MaxHiveTeamStaleAfter))
	return c
}
