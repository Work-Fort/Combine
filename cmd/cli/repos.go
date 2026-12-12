package cli

import (
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

type repoItem struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	ProjectName string    `json:"project_name"`
	Private     bool      `json:"private"`
	Mirror      bool      `json:"mirror"`
	Hidden      bool      `json:"hidden"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// NewReposCmd returns the Bash-first `combine repos` command group.
func NewReposCmd() *cobra.Command {
	opts := &cliOptions{}

	reposCmd := &cobra.Command{
		Use:   "repos",
		Short: "Manage Combine Git repositories",
		Long:  "Create, inspect, update, list, and delete repositories via Combine's REST API.",
	}
	opts.bindPersistentFlags(reposCmd)

	reposCmd.AddCommand(
		newReposListCmd(opts),
		newReposGetCmd(opts),
		newReposCreateCmd(opts),
		newReposUpdateCmd(opts),
		newReposDeleteCmd(opts),
	)
	return reposCmd
}

func newReposListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List accessible repositories",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var items []repoItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, "/api/v1/repos", nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "NAME\tPRIVATE\tHIDDEN\tDESCRIPTION")
			for _, r := range items {
				_, _ = fmt.Fprintf(tw, "%s\t%t\t%t\t%s\n", r.Name, r.Private, r.Hidden, oneLine(r.Description, 60))
			}
			return tw.Flush()
		},
	}
}

func newReposGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo>",
		Short: "Show repository metadata",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			var item repoItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, apiclient.RepoPath(args[0]), nil, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "name:\t%s\nprivate:\t%t\nhidden:\t%t\nproject:\t%s\ndescription:\t%s\n",
				item.Name, item.Private, item.Hidden, item.ProjectName, item.Description)
			return tw.Flush()
		},
	}
}

func newReposCreateCmd(opts *cliOptions) *cobra.Command {
	var desc string
	var private bool

	createCmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			payload := map[string]any{
				"name": args[0],
			}
			if desc != "" {
				payload["description"] = desc
			}
			if c.Flags().Changed("private") {
				payload["private"] = private
			}
			var item repoItem
			raw, err := client.DoJSON(c.Context(), http.MethodPost, "/api/v1/repos", payload, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created %s (private=%t)\n", item.Name, item.Private)
			return err
		},
	}
	createCmd.Flags().StringVar(&desc, "description", "", "Repository description")
	createCmd.Flags().BoolVar(&private, "private", false, "Make repository private")
	return createCmd
}

func newReposUpdateCmd(opts *cliOptions) *cobra.Command {
	var desc, projectName string
	var private, hidden bool

	updateCmd := &cobra.Command{
		Use:   "update <repo>",
		Short: "Update repository settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			payload := map[string]any{}
			if c.Flags().Changed("description") {
				payload["description"] = desc
			}
			if c.Flags().Changed("private") {
				payload["private"] = private
			}
			if c.Flags().Changed("hidden") {
				payload["hidden"] = hidden
			}
			if c.Flags().Changed("project-name") {
				payload["project_name"] = projectName
			}
			if len(payload) == 0 {
				return fmt.Errorf("specify at least one field flag to update")
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var item repoItem
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, apiclient.RepoPath(args[0]), payload, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated %s (private=%t hidden=%t)\n", item.Name, item.Private, item.Hidden)
			return err
		},
	}
	updateCmd.Flags().StringVar(&desc, "description", "", "New repository description")
	updateCmd.Flags().BoolVar(&private, "private", false, "Set private visibility")
	updateCmd.Flags().BoolVar(&hidden, "hidden", false, "Set hidden flag")
	updateCmd.Flags().StringVar(&projectName, "project-name", "", "Set project display name")
	return updateCmd
}

func newReposDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <repo>",
		Short: "Delete a repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.client()
			if err != nil {
				return err
			}
			raw, err := client.DoJSON(c.Context(), http.MethodDelete, apiclient.RepoPath(args[0]), nil, nil)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				if len(raw) == 0 {
					return writeJSONBytes(c.OutOrStdout(), []byte(`{"deleted":true}`))
				}
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "deleted %s\n", args[0])
			return err
		},
	}
}
