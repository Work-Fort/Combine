package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

const apiSettings = "/api/v1/settings"

type settingView struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Source      string `json:"source"`
	Default     string `json:"default"`
	Description string `json:"description"`
	Error       string `json:"error"`
}

// NewSettingsCmd creates the command managing the daemon's settings.
func NewSettingsCmd() *cobra.Command {
	o := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "settings",
		Short: "Show and change server settings (policy:admin)",
		Long:  "Show and change the operational server settings stored in the database. Changes apply without a restart. Requires policy:admin.",
	}
	o.bindPersistentFlags(cmd)

	// run sends one request and prints the response with show, or as JSON.
	run := func(c *cobra.Command, method, path string, body any, show func(io.Writer, []byte) error) error {
		client, err := o.client()
		if err != nil {
			return err
		}
		raw, err := client.DoJSON(c.Context(), method, apiSettings+path, body, nil)
		if err != nil {
			return err
		}
		if o.jsonOut {
			return writeJSONBytes(c.OutOrStdout(), raw)
		}
		return show(c.OutOrStdout(), raw)
	}

	cmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "List settings, their values and where each value comes from",
			Args:  cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				return run(c, http.MethodGet, "", nil, showSettings)
			},
		},
		&cobra.Command{
			Use:   "get <setting>",
			Short: "Show one setting",
			Args:  cobra.ExactArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				return run(c, http.MethodGet, "/"+url.PathEscape(args[0]), nil, showSetting)
			},
		},
		&cobra.Command{
			Use:   "set <setting> <value>",
			Short: "Change a setting in the database, without a restart",
			Example: "  combine settings set git_maintenance_schedule \"@every 30m\"\n" +
				"  combine settings set upstream_sync_schedule disabled",
			Args: cobra.ExactArgs(2),
			RunE: func(c *cobra.Command, args []string) error {
				return run(c, http.MethodPut, "/"+url.PathEscape(args[0]), map[string]string{"value": args[1]}, showSetting)
			},
		},
		&cobra.Command{
			Use:   "changes",
			Short: "List setting changes and who made them, newest first",
			Args:  cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				return run(c, http.MethodGet, "/changes", nil, showSettingChanges)
			},
		},
	)
	return cmd
}

func showSettings(out io.Writer, raw []byte) error {
	var list []settingView
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	w := newTabWriter(out)
	fmt.Fprintln(w, "SETTING\tVALUE\tSOURCE\tDEFAULT")
	for _, s := range list {
		value := s.Value
		if s.Error != "" {
			value += " (invalid)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Key, value, s.Source, s.Default)
	}
	return w.Flush()
}

func showSetting(out io.Writer, raw []byte) error {
	var s settingView
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	w := newTabWriter(out)
	fmt.Fprintf(w, "Setting:\t%s\nValue:\t%s\nSource:\t%s\nDefault:\t%s\nDescription:\t%s\n", s.Key, s.Value, s.Source, s.Default, s.Description)
	if s.Error != "" {
		fmt.Fprintf(w, "Error:\t%s\n", s.Error)
	}
	return w.Flush()
}

func showSettingChanges(out io.Writer, raw []byte) error {
	var changes []struct {
		Key        string    `json:"key"`
		OldValue   string    `json:"old_value"`
		NewValue   string    `json:"new_value"`
		ActorName  string    `json:"actor_name"`
		AuthMethod string    `json:"auth_method"`
		CreatedAt  time.Time `json:"created_at"`
	}
	if err := json.Unmarshal(raw, &changes); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	w := newTabWriter(out)
	fmt.Fprintln(w, "TIME\tSETTING\tOLD\tNEW\tBY\tAUTH")
	for _, c := range changes {
		old := c.OldValue
		if old == "" {
			old = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", c.CreatedAt.Format(time.RFC3339), c.Key, old, c.NewValue, c.ActorName, c.AuthMethod)
	}
	return w.Flush()
}
