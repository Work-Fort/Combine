package cli

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

// NewWhoamiCmd creates the command showing who the daemon says is calling.
func NewWhoamiCmd() *cobra.Command {
	o := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "whoami",
		Short: "Show your identity and whether you are a super admin",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := o.client()
			if err != nil {
				return err
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/api/v1/user", nil, nil)
			if err != nil {
				return err
			}
			if o.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			var user struct {
				Subject        string `json:"subject"`
				Username       string `json:"username"`
				AuthMethod     string `json:"auth_method"`
				SuperAdmin     bool   `json:"super_admin"`
				SuperAdminNote string `json:"super_admin_note"`
			}
			if err := json.Unmarshal(raw, &user); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			w := newTabWriter(c.OutOrStdout())
			fmt.Fprintf(w, "Username:\t%s\nSubject:\t%s\nAuth method:\t%s\nSuper admin:\t%t\n",
				user.Username, user.Subject, user.AuthMethod, user.SuperAdmin)
			if user.SuperAdminNote != "" {
				fmt.Fprintf(w, "Note:\t%s\n", user.SuperAdminNote)
			}
			return w.Flush()
		},
	}
	o.bindPersistentFlags(cmd)
	return cmd
}
