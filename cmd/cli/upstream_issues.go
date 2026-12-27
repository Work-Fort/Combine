package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

const onBehalfOfUsage = "Who this is done for, recorded in Combine's audit log only"

func newUpstreamIssuesCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "issues",
		Aliases: []string{"issue"},
		Short:   "List, read, comment on, close and reopen issues on a repository's upstream forge",
		Long: `List, read, comment on, close and reopen issues on a repository's upstream
forge (GitHub). Combine calls the forge with the repository's upstream token,
which never leaves the daemon. For Combine's own issues, use "combine issues".

Reading needs issue:read on the repository; commenting, closing and reopening
need issue:write. Pull requests are not issues here: see "combine upstream prs".`,
	}
	cmd.AddCommand(
		newUpstreamIssuesListCmd(opts), newUpstreamIssuesGetCmd(opts), newUpstreamIssuesCommentCmd(opts),
		newUpstreamIssuesCloseCmd(opts), newUpstreamIssuesReopenCmd(opts),
	)
	return cmd
}

func upstreamIssuePath(repo, number string) (string, error) {
	n, err := parsePositiveNumber(number, "issue number")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/upstream/issues/%d", apiclient.RepoPath(repo), n), nil
}

func upstreamIssueStatus(i *combinev1.UpstreamIssue) string {
	if i.State == "closed" && i.StateReason != "" {
		return "closed (" + i.StateReason + ")"
	}
	return i.State
}

func newUpstreamIssuesListCmd(opts *cliOptions) *cobra.Command {
	var state, cursor string
	var limit int
	cmd := &cobra.Command{
		Use:   "list <repo> [--state open|closed|all] [--limit <n>] [--cursor <cursor>]",
		Short: "List issues on the upstream forge, newest first (issue:read)",
		Long: `List issues on the upstream forge, newest first, a page at a time. If there are
more, the command prints the --cursor of the next page to stderr (--json:
next_cursor). A page may hold fewer issues than --limit and still have a next one.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{}
			if state != "" {
				q.Set("state", state)
			}
			if c.Flags().Changed("limit") {
				q.Set("limit", strconv.Itoa(limit))
			}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			path := apiclient.RepoPath(args[0]) + "/upstream/issues"
			if enc := q.Encode(); enc != "" {
				path += "?" + enc
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var res combinev1.ListUpstreamIssuesResponse
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "NUMBER\tSTATE\tAUTHOR\tLABELS\tCOMMENTS\tTITLE")
			for _, i := range res.Issues {
				_, _ = fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%d\t%s\n", i.Number, upstreamIssueStatus(i), i.Author, strings.Join(i.Labels, ","), i.CommentsCount, oneLine(i.Title, 70))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			if res.NextCursor != "" {
				_, _ = fmt.Fprintf(c.ErrOrStderr(), "more issues: --cursor %s\n", res.NextCursor)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&state, "state", "", "open (default), closed or all")
	cmd.Flags().IntVar(&limit, "limit", 0, "Most issues to list, 1 to 100 (default 30)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue after the page that printed this cursor")
	return cmd
}

func newUpstreamIssuesGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo> <number>",
		Short: "Show an issue on the upstream forge with its comments (issue:read)",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path, err := upstreamIssuePath(args[0], args[1])
			if err != nil {
				return err
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var i combinev1.UpstreamIssue
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &i)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			_, _ = fmt.Fprintf(out, "#%d %s\n", i.Number, i.Title)
			_, _ = fmt.Fprintf(out, "State:     %s\n", upstreamIssueStatus(&i))
			_, _ = fmt.Fprintf(out, "Author:    %s\n", i.Author)
			if len(i.Labels) > 0 {
				_, _ = fmt.Fprintf(out, "Labels:    %s\n", strings.Join(i.Labels, ", "))
			}
			if len(i.Assignees) > 0 {
				_, _ = fmt.Fprintf(out, "Assignees: %s\n", strings.Join(i.Assignees, ", "))
			}
			_, _ = fmt.Fprintf(out, "URL:       %s\n", i.Url)
			if i.Body != "" {
				_, _ = fmt.Fprintf(out, "\n%s\n", i.Body)
			}
			for _, cm := range i.Comments {
				_, _ = fmt.Fprintf(out, "\n--- %s, %s\n%s\n", cm.Author, cm.CreatedAt.AsTime().Format(time.RFC3339), cm.Body)
			}
			if more := int(i.CommentsCount) - len(i.Comments); more > 0 {
				_, _ = fmt.Fprintf(out, "\n%d newer comments are not shown\n", more)
			}
			return nil
		},
	}
}

func newUpstreamIssuesCommentCmd(opts *cliOptions) *cobra.Command {
	var body, bodyFile string
	cmd := &cobra.Command{
		Use:   "comment <repo> <number> --body ... | --body-file <file>",
		Short: "Comment on an issue on the upstream forge (issue:write)",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path, err := upstreamIssuePath(args[0], args[1])
			if err != nil {
				return err
			}
			text, err := readBody(body, bodyFile, c.InOrStdin())
			if err != nil {
				return err
			}
			if strings.TrimSpace(text) == "" {
				return fmt.Errorf("--body or --body-file is required")
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var res combinev1.UpstreamIssueComment
			raw, err := client.DoJSON(c.Context(), http.MethodPost, path+"/comments", &combinev1.CommentUpstreamIssueRequest{Body: text}, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "commented on #%s: %s\n", args[1], res.Url)
			return err
		},
	}
	cmd.Flags().StringVar(&body, "body", "", "Comment text")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "Read the comment from a file (or - for stdin)")
	return cmd
}

func newUpstreamIssuesCloseCmd(opts *cliOptions) *cobra.Command {
	var req combinev1.CloseUpstreamIssueRequest
	cmd := &cobra.Command{
		Use:   "close <repo> <number> [--reason completed|not_planned] [--comment ...]",
		Short: "Close an issue on the upstream forge (issue:write)",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			req.Reason = strings.ReplaceAll(req.Reason, "-", "_")
			switch req.Reason {
			case "", "completed", "not_planned":
			default:
				return fmt.Errorf("--reason must be completed or not_planned")
			}
			return changeUpstreamIssue(c, opts, args, "/close", &req)
		},
	}
	cmd.Flags().StringVar(&req.Comment, "comment", "", "Comment to post before closing")
	cmd.Flags().StringVar(&req.Reason, "reason", "", "completed or not_planned (default: the forge's, completed on GitHub)")
	cmd.Flags().StringVar(&req.OnBehalfOf, "on-behalf-of", "", onBehalfOfUsage)
	return cmd
}

func newUpstreamIssuesReopenCmd(opts *cliOptions) *cobra.Command {
	var req combinev1.ReopenUpstreamIssueRequest
	cmd := &cobra.Command{
		Use:   "reopen <repo> <number> [--comment ...]",
		Short: "Reopen an issue on the upstream forge (issue:write)",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			return changeUpstreamIssue(c, opts, args, "/reopen", &req)
		},
	}
	cmd.Flags().StringVar(&req.Comment, "comment", "", "Comment to post before reopening")
	cmd.Flags().StringVar(&req.OnBehalfOf, "on-behalf-of", "", onBehalfOfUsage)
	return cmd
}

// changeUpstreamIssue posts req to an action of the issue args names, and
// prints the issue it answers with.
func changeUpstreamIssue(c *cobra.Command, opts *cliOptions, args []string, action string, req any) error {
	path, err := upstreamIssuePath(args[0], args[1])
	if err != nil {
		return err
	}
	client, err := opts.ciClient()
	if err != nil {
		return err
	}
	var i combinev1.UpstreamIssue
	raw, err := client.DoJSON(c.Context(), http.MethodPost, path+action, req, &i)
	if err != nil {
		return err
	}
	if opts.jsonOut {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "#%d %s: %s\n", i.Number, upstreamIssueStatus(&i), i.Url)
	return err
}
