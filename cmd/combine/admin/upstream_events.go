package admin

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/cmd"
	"github.com/Work-Fort/Combine/internal/app/backend"
)

func newUpstreamEventsCmd() *cobra.Command {
	var interval time.Duration
	var retentionDays int

	c := &cobra.Command{
		Use:                "upstream-events",
		Short:              "Show or change the GitHub event poller settings",
		Long:               "Show or change the server-wide GitHub event poller settings. They are stored in the database; a running daemon applies changes within seconds.",
		Args:               cobra.NoArgs,
		PersistentPreRunE:  cmd.ChainedInitBackendContext,
		PersistentPostRunE: cmd.CloseStoreContext,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			be := backend.FromContext(ctx)
			setInterval, setRetention := c.Flags().Changed("poll-interval"), c.Flags().Changed("retention-days")

			s, err := be.UpstreamEventSettings(ctx)
			if err != nil && !(setInterval && setRetention) {
				return err
			}
			if setInterval {
				s.PollInterval = interval
			}
			if setRetention {
				s.RetentionDays = retentionDays
			}
			if setInterval || setRetention {
				if err := be.SetUpstreamEventSettings(ctx, offlineSettingActor, s); err != nil {
					return err
				}
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "poll_interval=%s retention_days=%d\n", s.PollInterval, s.RetentionDays)
			return err
		},
	}
	c.Flags().DurationVar(&interval, "poll-interval", 0, "How often to poll each repository (0 disables polling, minimum 10s)")
	c.Flags().IntVar(&retentionDays, "retention-days", 0, "Days to keep events (0 keeps them forever)")
	return c
}
