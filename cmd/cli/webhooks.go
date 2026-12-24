package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// redeliverTimeout leaves room for a bulk call, which starts deliveries for
// two minutes.
const redeliverTimeout = 3 * time.Minute

// NewWebhooksCmd returns the command group for webhooks.
func NewWebhooksCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "webhooks",
		Short: "Send webhook deliveries again",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newWebhooksRedeliverCmd(opts))
	return cmd
}

func newWebhooksRedeliverCmd(opts *cliOptions) *cobra.Command {
	var failed bool
	var since string
	cmd := &cobra.Command{
		Use:   "redeliver <repo> <hook-id> (<delivery-id> | --failed --since <RFC 3339>)",
		Short: "Send a stored webhook delivery, or all failed ones since a time, again (webhook:admin)",
		Long: `Send a stored webhook delivery again: the same body, to the webhook's current URL,
with a new delivery ID and timestamp. The command fails if the receiver does not
accept it.

With --failed --since, send every delivery that failed since then again, oldest
first, except those already sent again. One call sends at most 500; run it again
if any remain.`,
		Example: `  combine webhooks redeliver org/repo 3 6f1c2e9a-e04b-11f1-8a53-0242ac120002
  combine webhooks redeliver org/repo 3 --failed --since 2026-12-23T15:54:00Z`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(c *cobra.Command, args []string) error {
			hook, err := parsePositiveNumber(args[1], "hook ID")
			if err != nil {
				return err
			}
			if failed == (len(args) == 3) {
				return errors.New("give either a delivery ID or --failed --since")
			}
			if failed != (since != "") {
				return errors.New("--failed and --since go together")
			}
			cfg := opts.clientCfg
			if cfg.Timeout <= 0 {
				cfg.Timeout = redeliverTimeout
			}
			path := apiclient.RepoPath(args[0]) + "/webhooks/" + strconv.FormatInt(hook, 10) + "/deliveries/"
			if failed {
				if _, err := time.Parse(time.RFC3339, since); err != nil {
					return fmt.Errorf("invalid --since %q: expected an RFC 3339 time, e.g. 2026-12-23T15:54:00Z", since)
				}
				return redeliverFailed(c, opts, cfg, path+"redeliver?"+url.Values{"failed": {"true"}, "since": {since}}.Encode())
			}
			return redeliverOne(c, opts, cfg, path+url.PathEscape(args[2])+"/redeliver")
		},
	}
	cmd.Flags().BoolVar(&failed, "failed", false, "Send all failed deliveries again that were not yet (needs --since)")
	cmd.Flags().StringVar(&since, "since", "", "With --failed: only deliveries since this RFC 3339 time")
	return cmd
}

func redeliverOne(c *cobra.Command, opts *cliOptions, cfg apiclient.Config, path string) error {
	client, err := apiclient.New(cfg)
	if err != nil {
		return err
	}
	var res struct {
		DeliveryID     string `json:"delivery_id"`
		Success        bool   `json:"success"`
		ResponseStatus int    `json:"response_status"`
		Error          string `json:"error"`
	}
	raw, err := client.DoJSON(c.Context(), http.MethodPost, path, nil, &res)
	if err != nil {
		return err
	}
	if opts.jsonOut {
		if err := writeJSONBytes(c.OutOrStdout(), raw); err != nil {
			return err
		}
	}
	if !res.Success {
		reason := res.Error
		if reason == "" {
			reason = fmt.Sprintf("the receiver answered %d", res.ResponseStatus)
		}
		return fmt.Errorf("delivery %s failed: %s", res.DeliveryID, reason)
	}
	if opts.jsonOut {
		return nil
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "sent as delivery %s: the receiver answered %d\n", res.DeliveryID, res.ResponseStatus)
	return err
}

func redeliverFailed(c *cobra.Command, opts *cliOptions, cfg apiclient.Config, path string) error {
	client, err := apiclient.New(cfg)
	if err != nil {
		return err
	}
	var res struct {
		Sent      int `json:"sent"`
		Skipped   int `json:"skipped"`
		Failed    int `json:"failed"`
		Remaining int `json:"remaining"`
	}
	raw, err := client.DoJSON(c.Context(), http.MethodPost, path, nil, &res)
	if err != nil {
		return err
	}
	if opts.jsonOut {
		err = writeJSONBytes(c.OutOrStdout(), raw)
	} else {
		_, err = fmt.Fprintf(c.OutOrStdout(), "sent %d, skipped %d (already sent again), failed %d, remaining %d\n",
			res.Sent, res.Skipped, res.Failed, res.Remaining)
	}
	if err != nil {
		return err
	}
	if res.Failed > 0 {
		return fmt.Errorf("%d deliveries failed again", res.Failed)
	}
	return nil
}
