package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/spf13/cobra"
)

const apiBundleCleanup = "/api/v1/bundles/cleanup"

// NewBundlesCmd creates the command managing the stored web bundles.
func NewBundlesCmd() *cobra.Command {
	o := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "bundles",
		Short: "Manage stored web bundles (policy:admin)",
	}
	o.bindPersistentFlags(cmd)

	var dryRun bool
	cleanup := &cobra.Command{
		Use:   "cleanup",
		Short: "Remove web bundles that are no longer needed",
		Long: "Remove web bundles that were never promoted, except the newest ones of each app (setting web_bundle_keep_unpromoted). " +
			"The daemon also does this by itself (setting web_bundle_cleanup_schedule). Requires policy:admin.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := o.client()
			if err != nil {
				return err
			}
			method := http.MethodPost
			if dryRun {
				method = http.MethodGet
			}
			raw, err := client.DoJSON(c.Context(), method, apiBundleCleanup, nil, nil)
			if err != nil {
				return err
			}
			if o.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return showBundleCleanup(c.OutOrStdout(), raw)
		},
	}
	cleanup.Flags().BoolVar(&dryRun, "dry-run", false, "Only list what would be removed and how much space it frees")
	cmd.AddCommand(cleanup)
	return cmd
}

func showBundleCleanup(out io.Writer, raw []byte) error {
	var resp struct {
		DryRun     bool   `json:"dry_run"`
		FreedBytes uint64 `json:"freed_bytes"`
		Removed    []struct {
			ProjectID  string    `json:"project_id"`
			AppID      string    `json:"app_id"`
			Digest     string    `json:"digest"`
			UploadedAt time.Time `json:"uploaded_at"`
			FreedBytes uint64    `json:"freed_bytes"`
		} `json:"removed"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if len(resp.Removed) > 0 {
		w := newTabWriter(out)
		fmt.Fprintln(w, "PROJECT\tAPP\tDIGEST\tUPLOADED\tFREES")
		for _, b := range resp.Removed {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", b.ProjectID, b.AppID, b.Digest, b.UploadedAt.Format(time.RFC3339), humanize.IBytes(b.FreedBytes))
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	verb := "Removed"
	if resp.DryRun {
		verb = "Would remove"
	}
	_, err := fmt.Fprintf(out, "%s %d web bundles, freeing %s.\n", verb, len(resp.Removed), humanize.IBytes(resp.FreedBytes))
	return err
}
