package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

type identityRef struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

type issueItem struct {
	Number     wireInt      `json:"number"`
	Title      string       `json:"title"`
	Body       string       `json:"body"`
	Status     string       `json:"status"`
	Resolution string       `json:"resolution"`
	Author     identityRef  `json:"author"`
	Assignee   *identityRef `json:"assignee,omitempty"`
	Labels     []string     `json:"labels"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
	ClosedAt   *time.Time   `json:"closed_at,omitempty"`
}

type commentItem struct {
	ID        wireInt     `json:"id"`
	Author    identityRef `json:"author"`
	Body      string      `json:"body"`
	CreatedAt time.Time   `json:"created_at"`
}

// NewIssuesCmd returns the Bash-first `combine issues` command group.
func NewIssuesCmd() *cobra.Command {
	opts := &cliOptions{}

	issuesCmd := &cobra.Command{
		Use:   "issues",
		Short: "Manage repository issues and issue comments",
		Long:  "List, inspect, create, update, and comment on issues via Combine's REST API.",
	}
	opts.bindPersistentFlags(issuesCmd)

	issuesCmd.AddCommand(
		newIssuesListCmd(opts),
		newIssuesGetCmd(opts),
		newIssuesCreateCmd(opts),
		newIssuesUpdateCmd(opts),
		newIssuesCommentsCmd(opts),
		newIssuesCommentCmd(opts),
	)
	return issuesCmd
}

func newIssuesListCmd(opts *cliOptions) *cobra.Command {
	var status, label, assignee string

	listCmd := &cobra.Command{
		Use:   "list <repo>",
		Short: "List issues in a repository",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{}
			if status != "" {
				q.Set("status", status)
			}
			if label != "" {
				q.Set("label", label)
			}
			if assignee != "" {
				q.Set("assignee", assignee)
			}
			reqPath := apiclient.RepoPath(args[0]) + "/issues"
			if enc := q.Encode(); enc != "" {
				reqPath += "?" + enc
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var items []issueItem
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "NUMBER\tSTATUS\tAUTHOR\tLABELS\tTITLE")
			for _, it := range items {
				_, _ = fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%s\n",
					it.Number, it.Status, it.Author.Username, strings.Join(it.Labels, ","), oneLine(it.Title, 70))
			}
			return tw.Flush()
		},
	}
	listCmd.Flags().StringVar(&status, "status", "", "Filter by status (open, in_progress, closed)")
	listCmd.Flags().StringVar(&label, "label", "", "Filter by label")
	listCmd.Flags().StringVar(&assignee, "assignee", "", "Filter by assignee ID")
	return listCmd
}

func newIssuesGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo> <number>",
		Short: "Get issue details",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "issue number")
			if err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var item issueItem
			reqPath := fmt.Sprintf("%s/issues/%d", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintf(tw, "#%d %s\nstatus:\t%s\nauthor:\t%s\nlabels:\t%s\n",
				item.Number, item.Title, item.Status, item.Author.Username, strings.Join(item.Labels, ", "))
			if err := tw.Flush(); err != nil {
				return err
			}
			if item.Body != "" {
				_, err = fmt.Fprintf(c.OutOrStdout(), "\n%s\n", item.Body)
				return err
			}
			return nil
		},
	}
}

func newIssuesCreateCmd(opts *cliOptions) *cobra.Command {
	var title, body, bodyFile, assignee string
	var labels []string

	createCmd := &cobra.Command{
		Use:   "create <repo>",
		Short: "Create an issue",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if strings.TrimSpace(title) == "" {
				return fmt.Errorf("--title is required")
			}
			resolvedBody, err := readBody(body, bodyFile, c.InOrStdin())
			if err != nil {
				return err
			}
			payload := map[string]any{
				"title": title,
			}
			if resolvedBody != "" {
				payload["body"] = resolvedBody
			}
			if len(labels) > 0 {
				payload["labels"] = labels
			}
			if assignee != "" {
				payload["assignee_id"] = assignee
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var item issueItem
			reqPath := apiclient.RepoPath(args[0]) + "/issues"
			raw, err := client.DoJSON(c.Context(), http.MethodPost, reqPath, payload, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created issue #%d: %s\n", item.Number, item.Title)
			return err
		},
	}
	createCmd.Flags().StringVar(&title, "title", "", "Issue title (required)")
	createCmd.Flags().StringVar(&body, "body", "", "Issue body")
	createCmd.Flags().StringVar(&bodyFile, "body-file", "", "Read issue body from file (or - for stdin)")
	createCmd.Flags().StringSliceVar(&labels, "label", nil, "Issue label (repeatable)")
	createCmd.Flags().StringVar(&assignee, "assignee", "", "Assignee identity ID")
	return createCmd
}

func newIssuesUpdateCmd(opts *cliOptions) *cobra.Command {
	var title, body, bodyFile, status, resolution, assignee string
	var labels []string

	updateCmd := &cobra.Command{
		Use:   "update <repo> <number>",
		Short: "Update an issue",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "issue number")
			if err != nil {
				return err
			}
			resolvedBody, err := readBody(body, bodyFile, c.InOrStdin())
			if err != nil {
				return err
			}
			payload := map[string]any{}
			if c.Flags().Changed("title") {
				payload["title"] = title
			}
			if c.Flags().Changed("body") || c.Flags().Changed("body-file") {
				payload["body"] = resolvedBody
			}
			if c.Flags().Changed("status") {
				payload["status"] = status
			}
			if c.Flags().Changed("resolution") {
				payload["resolution"] = resolution
			}
			if c.Flags().Changed("label") {
				payload["labels"] = labels
			}
			if c.Flags().Changed("assignee") {
				payload["assignee_id"] = assignee
			}
			if len(payload) == 0 {
				return fmt.Errorf("specify at least one field flag to update")
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var item issueItem
			reqPath := fmt.Sprintf("%s/issues/%d", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, reqPath, payload, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated issue #%d (status=%s)\n", item.Number, item.Status)
			return err
		},
	}
	updateCmd.Flags().StringVar(&title, "title", "", "New issue title")
	updateCmd.Flags().StringVar(&body, "body", "", "New issue body")
	updateCmd.Flags().StringVar(&bodyFile, "body-file", "", "Read new issue body from file (or - for stdin)")
	updateCmd.Flags().StringVar(&status, "status", "", "New status (open, in_progress, closed)")
	updateCmd.Flags().StringVar(&resolution, "resolution", "", "Resolution (fixed, duplicate, wont_fix)")
	updateCmd.Flags().StringSliceVar(&labels, "label", nil, "Replace issue labels")
	updateCmd.Flags().StringVar(&assignee, "assignee", "", "Assignee identity ID")
	return updateCmd
}

func newIssuesCommentsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "comments <repo> <number>",
		Short: "List comments on an issue",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "issue number")
			if err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var items []commentItem
			reqPath := fmt.Sprintf("%s/issues/%d/comments", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tAUTHOR\tBODY")
			for _, it := range items {
				_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\n", it.ID, it.Author.Username, oneLine(it.Body, 80))
			}
			return tw.Flush()
		},
	}
}

func newIssuesCommentCmd(opts *cliOptions) *cobra.Command {
	var body, bodyFile string

	commentCmd := &cobra.Command{
		Use:   "comment <repo> <number>",
		Short: "Add a comment to an issue",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "issue number")
			if err != nil {
				return err
			}
			resolvedBody, err := readBody(body, bodyFile, c.InOrStdin())
			if err != nil {
				return err
			}
			if strings.TrimSpace(resolvedBody) == "" {
				return fmt.Errorf("--body or --body-file is required")
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var item commentItem
			reqPath := fmt.Sprintf("%s/issues/%d/comments", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodPost, reqPath, map[string]any{"body": resolvedBody}, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "comment #%d posted on issue #%d\n", item.ID, num)
			return err
		},
	}
	commentCmd.Flags().StringVar(&body, "body", "", "Comment body")
	commentCmd.Flags().StringVar(&bodyFile, "body-file", "", "Read comment body from file (or - for stdin)")
	return commentCmd
}
