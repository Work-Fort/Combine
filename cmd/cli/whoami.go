package cli

import (
	"fmt"
	"net/http"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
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
			var user combinev1.CurrentUser
			if err := wire.Unmarshal(raw, &user); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			w := newTabWriter(c.OutOrStdout())
			fmt.Fprintf(w, "Username:\t%s\nSubject:\t%s\nAuth method:\t%s\nSuper admin:\t%t\n",
				user.Username, user.Subject, user.AuthMethod, user.SuperAdmin)
			if user.SuperAdminNote != "" {
				fmt.Fprintf(w, "Note:\t%s\n", user.SuperAdminNote)
			}
			if len(user.Teams) > 0 {
				fmt.Fprintf(w, "Teams:\t%s\n", strings.Join(user.Teams, ", "))
			}
			return w.Flush()
		},
	}
	o.bindPersistentFlags(cmd)
	return cmd
}
