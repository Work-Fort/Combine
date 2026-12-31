package cli

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// NewPRsCmd returns the Bash-first `combine prs` command group.
func NewPRsCmd() *cobra.Command {
	opts := &cliOptions{}

	prsCmd := &cobra.Command{
		Use:   "prs",
		Short: "Manage pull requests",
		Long:  "List, inspect, create, update, diff, and merge pull requests via Combine's REST API.",
	}
	opts.bindPersistentFlags(prsCmd)

	prsCmd.AddCommand(
		newPRsListCmd(opts),
		newPRsGetCmd(opts),
		newPRsCreateCmd(opts),
		newPRsUpdateCmd(opts),
		newPRsMergeCmd(opts),
		newPRsDiffCmd(opts),
		newPRsCommitsCmd(opts),
		newPRsFilesCmd(opts),
	)
	return prsCmd
}

func newPRsListCmd(opts *cliOptions) *cobra.Command {
	var (
		status, repo, query string
		page, limit         int
	)

	listCmd := &cobra.Command{
		Use:   "list [repo]",
		Short: "List pull requests in one repository or in all of them",
		Long: "List the pull requests of a repository. Without <repo>, list those of every repository you can read, open ones by default; " +
			"--repo, --query, --page and --limit work only there.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 0 {
				return listAllPRs(c, opts, status, repo, query, page, limit)
			}
			for _, f := range []string{"repo", "query", "page", "limit"} {
				if c.Flags().Changed(f) {
					return fmt.Errorf("--%s can't be used with <repo>", f)
				}
			}
			reqPath := apiclient.RepoPath(args[0]) + "/pulls"
			if status != "" {
				q := url.Values{}
				q.Set("status", status)
				reqPath += "?" + q.Encode()
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var items messageList[*combinev1.PullRequest]
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "NUMBER\tSTATUS\tHEAD -> BASE\tAUTHOR\tTITLE")
			for _, pr := range items {
				_, _ = fmt.Fprintf(tw, "#%d\t%s\t%s -> %s\t%s\t%s\n",
					pr.Number, pr.Status, pr.SourceBranch, pr.TargetBranch, pr.Author.GetUsername(), oneLine(pr.Title, 60))
			}
			return tw.Flush()
		},
	}
	listCmd.Flags().StringVar(&status, "status", "", "Filter by status (open, closed, merged; without <repo> also all)")
	listCmd.Flags().StringVar(&repo, "repo", "", "Without <repo>: only this repository")
	listCmd.Flags().StringVar(&query, "query", "", "Without <repo>: only pull requests that match this text")
	listCmd.Flags().IntVar(&page, "page", 1, "Without <repo>: page, from 1")
	listCmd.Flags().IntVar(&limit, "limit", defaultPRPage, "Without <repo>: pull requests per page, at most 200")
	return listCmd
}

// Page sizes of GET /api/v1/pulls.
const (
	defaultPRPage = 50
	maxPRPage     = 200
)

// listAllPRs lists pull requests across repositories.
func listAllPRs(c *cobra.Command, opts *cliOptions, status, repo, query string, page, limit int) error {
	q := url.Values{}
	setQuery(q, "status", status)
	setQuery(q, "repo", repo)
	setQuery(q, "q", query)
	if err := setPageQuery(c, q, page, limit); err != nil {
		return err
	}
	client, err := opts.client()
	if err != nil {
		return err
	}
	var items messageList[*combinev1.PullRequest]
	raw, err := client.DoJSON(c.Context(), http.MethodGet, withQuery("/api/v1/pulls", q), nil, &items)
	if err != nil {
		return err
	}
	if opts.jsonOut {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	tw := newTabWriter(c.OutOrStdout())
	_, _ = fmt.Fprintln(tw, "REPO\tNUMBER\tSTATUS\tHEAD -> BASE\tAUTHOR\tREVIEW\tCI\tTITLE")
	for _, pr := range items {
		_, _ = fmt.Fprintf(tw, "%s\t#%d\t%s\t%s -> %s\t%s\t%s\t%s\t%s\n", pr.Repo, pr.Number, pr.Status, pr.SourceBranch, pr.TargetBranch,
			pr.Author.GetUsername(), cmp.Or(pr.ReviewState, "-"), cmp.Or(pr.CiState, "-"), oneLine(pr.Title, 60))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(items) >= min(limit, maxPRPage) {
		_, _ = fmt.Fprintf(c.ErrOrStderr(), "there may be more pull requests: --page %d\n", page+1)
	}
	return nil
}

func newPRsGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo> <number>",
		Short: "Get pull request details",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "pull request number")
			if err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var pr combinev1.PullRequest
			reqPath := fmt.Sprintf("%s/pulls/%d", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &pr)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			mergeableStr := "unknown"
			if pr.Mergeable != nil {
				mergeableStr = fmt.Sprintf("%t", *pr.Mergeable)
			}
			_, _ = fmt.Fprintf(tw, "#%d %s\nstatus:\t%s\nbranches:\t%s -> %s\nauthor:\t%s\nmergeable:\t%s\n",
				pr.Number, pr.Title, pr.Status, pr.SourceBranch, pr.TargetBranch, pr.Author.GetUsername(), mergeableStr)
			if err := tw.Flush(); err != nil {
				return err
			}
			if pr.Body != "" {
				_, err = fmt.Fprintf(c.OutOrStdout(), "\n%s\n", pr.Body)
				return err
			}
			return nil
		},
	}
}

func newPRsCreateCmd(opts *cliOptions) *cobra.Command {
	var title, source, target, body, bodyFile, assignee string

	createCmd := &cobra.Command{
		Use:   "create <repo>",
		Short: "Create a pull request",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if strings.TrimSpace(title) == "" {
				return fmt.Errorf("--title is required")
			}
			if strings.TrimSpace(source) == "" {
				return fmt.Errorf("--source is required")
			}
			resolvedBody, err := readBody(body, bodyFile, c.InOrStdin())
			if err != nil {
				return err
			}
			payload := map[string]any{
				"title":         title,
				"source_branch": source,
				"target_branch": target,
			}
			if resolvedBody != "" {
				payload["body"] = resolvedBody
			}
			if assignee != "" {
				payload["assignee_id"] = assignee
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var pr combinev1.PullRequest
			reqPath := apiclient.RepoPath(args[0]) + "/pulls"
			raw, err := client.DoJSON(c.Context(), http.MethodPost, reqPath, payload, &pr)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "created PR #%d (%s -> %s): %s\n",
				pr.Number, pr.SourceBranch, pr.TargetBranch, pr.Title)
			return err
		},
	}
	createCmd.Flags().StringVar(&title, "title", "", "Pull request title (required)")
	createCmd.Flags().StringVar(&source, "source", "", "Source branch (required)")
	createCmd.Flags().StringVar(&target, "target", "main", "Target branch")
	createCmd.Flags().StringVar(&body, "body", "", "Pull request description")
	createCmd.Flags().StringVar(&bodyFile, "body-file", "", "Read description from file (or - for stdin)")
	createCmd.Flags().StringVar(&assignee, "assignee", "", "Assignee identity ID")
	return createCmd
}

func newPRsUpdateCmd(opts *cliOptions) *cobra.Command {
	var title, body, bodyFile, status, assignee string

	updateCmd := &cobra.Command{
		Use:   "update <repo> <number>",
		Short: "Update a pull request",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "pull request number")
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
			var pr combinev1.PullRequest
			reqPath := fmt.Sprintf("%s/pulls/%d", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, reqPath, payload, &pr)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated PR #%d (status=%s)\n", pr.Number, pr.Status)
			return err
		},
	}
	updateCmd.Flags().StringVar(&title, "title", "", "New PR title")
	updateCmd.Flags().StringVar(&body, "body", "", "New PR body")
	updateCmd.Flags().StringVar(&bodyFile, "body-file", "", "Read new PR body from file (or - for stdin)")
	updateCmd.Flags().StringVar(&status, "status", "", "New status (open, closed)")
	updateCmd.Flags().StringVar(&assignee, "assignee", "", "Assignee identity ID")
	return updateCmd
}

func newPRsMergeCmd(opts *cliOptions) *cobra.Command {
	var method, message, headSHA string

	mergeCmd := &cobra.Command{
		Use:   "merge <repo> <number>",
		Short: "Merge a pull request",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "pull request number")
			if err != nil {
				return err
			}
			switch method {
			case "merge", "squash", "rebase":
			default:
				return fmt.Errorf("invalid --method %q (expected merge, squash, or rebase)", method)
			}
			payload := map[string]any{
				"merge_method": method,
			}
			if message != "" {
				payload["message"] = message
			}
			if headSHA != "" {
				payload["expected_head_sha"] = headSHA
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var pr combinev1.PullRequest
			reqPath := fmt.Sprintf("%s/pulls/%d/merge", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodPost, reqPath, payload, &pr)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "merged PR #%d via %s\n", pr.Number, method)
			return err
		},
	}
	mergeCmd.Flags().StringVar(&method, "method", "merge", "Merge method (merge, squash, rebase)")
	mergeCmd.Flags().StringVar(&message, "message", "", "Optional merge commit message")
	mergeCmd.Flags().StringVar(&headSHA, "head-sha", "", "Full commit SHA the source branch must be at (required if only people may merge)")
	return mergeCmd
}

func newPRsDiffCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "diff <repo> <number>",
		Short: "Print unified diff for a pull request",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "pull request number")
			if err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			reqPath := fmt.Sprintf("%s/pulls/%d/diff", apiclient.RepoPath(args[0]), num)
			raw, status, err := client.Do(c.Context(), http.MethodGet, reqPath, nil)
			if err != nil {
				return err
			}
			if status >= http.StatusBadRequest {
				return &apiclient.APIError{StatusCode: status, RawBody: strings.TrimSpace(string(raw))}
			}
			_, err = c.OutOrStdout().Write(raw)
			return err
		},
	}
}

func newPRsCommitsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "commits <repo> <number>",
		Short: "List commits on a pull request",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "pull request number")
			if err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var items messageList[*combinev1.RepoCommit]
			reqPath := fmt.Sprintf("%s/pulls/%d/commits", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "SHA\tAUTHOR\tMESSAGE")
			for _, it := range items {
				shortSHA := it.Sha
				if len(shortSHA) > 12 {
					shortSHA = shortSHA[:12]
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", shortSHA, it.Author, oneLine(it.Message, 70))
			}
			return tw.Flush()
		},
	}
}

func newPRsFilesCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "files <repo> <number>",
		Short: "List files changed in a pull request",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "pull request number")
			if err != nil {
				return err
			}
			client, err := opts.client()
			if err != nil {
				return err
			}
			var items messageList[*combinev1.PullRequestFile]
			reqPath := fmt.Sprintf("%s/pulls/%d/files", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "STATUS\tADD\tDEL\tFILE")
			for _, f := range items {
				_, _ = fmt.Fprintf(tw, "%s\t+%d\t-%d\t%s\n", f.Status, f.Additions, f.Deletions, f.Filename)
			}
			return tw.Flush()
		},
	}
}
