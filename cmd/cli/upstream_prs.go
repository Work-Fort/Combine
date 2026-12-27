package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// NewUpstreamCmd returns the upstream command, which acts on a repository's
// upstream forge (GitHub) through Combine.
func NewUpstreamCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "upstream",
		Short: "Act on a repository's upstream forge (GitHub) through Combine",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newUpstreamPRsCmd(opts), newUpstreamIssuesCmd(opts))
	return cmd
}

func newUpstreamPRsCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "prs",
		Aliases: []string{"pr"},
		Short:   "List, read, update, review, merge and close pull requests on a repository's upstream forge",
		Long: `List, read, update, review, merge and close pull requests on a repository's
upstream forge (GitHub), e.g. Dependabot or external contributions. Combine calls the
forge with the repository's upstream token, which never leaves the daemon.

Reading needs pr:read on the repository. Updating, reviewing and closing need
pr:write, merging pr:merge, on the pull request's target branch.`,
	}
	cmd.AddCommand(
		newUpstreamPRsListCmd(opts), newUpstreamPRsGetCmd(opts), newUpstreamPRsUpdateCmd(opts),
		newUpstreamPRsReviewCmd(opts), newUpstreamPRsMergeCmd(opts), newUpstreamPRsCloseCmd(opts),
	)
	return cmd
}

func upstreamPRStatus(p *combinev1.UpstreamPullRequest) string {
	switch {
	case p.Merged:
		return "merged"
	case p.Draft && p.State == "open":
		return "draft"
	}
	return p.State
}

func upstreamPRPath(repo, number string) (string, error) {
	n, err := strconv.Atoi(number)
	if err != nil || n <= 0 {
		return "", fmt.Errorf("invalid pull request number %q", number)
	}
	return apiclient.RepoPath(repo) + "/upstream/prs/" + strconv.Itoa(n), nil
}

func newUpstreamPRsListCmd(opts *cliOptions) *cobra.Command {
	var state string
	cmd := &cobra.Command{
		Use:   "list <repo> [--state open|closed|all]",
		Short: "List pull requests on the upstream forge (pr:read)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var res combinev1.ListUpstreamPullRequestsResponse
			path := apiclient.RepoPath(args[0]) + "/upstream/prs"
			if state != "" {
				path += "?" + url.Values{"state": {state}}.Encode()
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "NUMBER\tSTATE\tAUTHOR\tBRANCH\tHEAD\tTITLE")
			for _, p := range res.PullRequests {
				_, _ = fmt.Fprintf(tw, "#%d\t%s\t%s\t%s -> %s\t%s\t%s\n", p.Number, upstreamPRStatus(p), p.Author, p.SourceBranch, p.TargetBranch, shortSHA(p.HeadSha), p.Title)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&state, "state", "", "open (default), closed or all")
	return cmd
}

func newUpstreamPRsGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <repo> <number>",
		Short: "Show a pull request on the upstream forge (pr:read)",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path, err := upstreamPRPath(args[0], args[1])
			if err != nil {
				return err
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var p combinev1.UpstreamPullRequest
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &p)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			_, _ = fmt.Fprintf(out, "#%d %s\n", p.Number, p.Title)
			_, _ = fmt.Fprintf(out, "State:   %s\n", upstreamPRStatus(&p))
			_, _ = fmt.Fprintf(out, "Author:  %s\n", p.Author)
			from := p.SourceBranch
			if p.HeadRepo != "" {
				from = p.HeadRepo + ":" + p.SourceBranch
			}
			_, _ = fmt.Fprintf(out, "Branch:  %s -> %s\n", from, p.TargetBranch)
			_, _ = fmt.Fprintf(out, "Head:    %s\n", p.HeadSha)
			if p.MergeSha != "" {
				_, _ = fmt.Fprintf(out, "Merge:   %s\n", p.MergeSha)
			}
			if p.Mergeable != nil || p.MergeableState != "" {
				m := "unknown"
				if p.Mergeable != nil {
					m = strconv.FormatBool(*p.Mergeable)
				}
				_, _ = fmt.Fprintf(out, "Mergeable: %s (%s)\n", m, p.MergeableState)
			}
			_, _ = fmt.Fprintf(out, "URL:     %s\n", p.Url)
			if p.Body != "" {
				_, _ = fmt.Fprintf(out, "\n%s\n", p.Body)
			}
			return nil
		},
	}
}

func newUpstreamPRsUpdateCmd(opts *cliOptions) *cobra.Command {
	var base, title, body, onBehalfOf string
	cmd := &cobra.Command{
		Use:   "update <repo> <number> [--base <branch>] [--title <text>] [--body <text>]",
		Short: "Change the base branch, title or body of a pull request on the upstream forge (pr:write)",
		Long: `Change the base branch, title or body of a pull request on the upstream forge.
At least one is required; the others stay as they are. --body "" clears the
body. Needs pr:write on the pull request's target branch and, with --base, on
the new base branch too. --on-behalf-of is recorded in Combine's audit log
only, never on the forge.`,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path, err := upstreamPRPath(args[0], args[1])
			if err != nil {
				return err
			}
			req := &combinev1.PatchUpstreamPullRequestRequest{OnBehalfOf: onBehalfOf}
			if c.Flags().Changed("base") {
				req.Base = &base
			}
			if c.Flags().Changed("title") {
				req.Title = &title
			}
			if c.Flags().Changed("body") {
				req.Body = &body
			}
			if req.Base == nil && req.Title == nil && req.Body == nil {
				return fmt.Errorf("--base, --title or --body is required")
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			var p combinev1.UpstreamPullRequest
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, path, req, &p)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "updated #%d %s (%s -> %s): %s\n", p.Number, p.Title, p.SourceBranch, p.TargetBranch, p.Url)
			return err
		},
	}
	cmd.Flags().StringVar(&base, "base", "", "New base (target) branch")
	cmd.Flags().StringVar(&title, "title", "", "New title")
	cmd.Flags().StringVar(&body, "body", "", "New body; empty clears it")
	cmd.Flags().StringVar(&onBehalfOf, "on-behalf-of", "", "Who this is done for, recorded in Combine's audit log only")
	return cmd
}

func newUpstreamPRsReviewCmd(opts *cliOptions) *cobra.Command {
	var event, body, headSHA, onBehalfOf string
	cmd := &cobra.Command{
		Use:   "review <repo> <number> --event approve|comment|request-changes [--body ...] [--head-sha ...]",
		Short: "Review a pull request on the upstream forge (pr:write on its target branch)",
		Long: `Submit a review on a pull request on the upstream forge. comment and
request-changes need --body. --head-sha pins the reviewed commit: the review is
refused if the pull request's head moved. --on-behalf-of is recorded in
Combine's audit log only, never on the forge.`,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path, err := upstreamPRPath(args[0], args[1])
			if err != nil {
				return err
			}
			ev := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(event), "-", "_"))
			switch ev {
			case "APPROVE", "COMMENT", "REQUEST_CHANGES":
			default:
				return fmt.Errorf("--event must be approve, comment or request-changes")
			}
			if ev != "APPROVE" && strings.TrimSpace(body) == "" {
				return fmt.Errorf("--body is required for --event %s", event)
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			payload := map[string]any{"event": ev}
			setIf(payload, "body", body)
			setIf(payload, "head_sha", headSHA)
			setIf(payload, "on_behalf_of", onBehalfOf)
			var res combinev1.ReviewUpstreamPullRequestResponse
			raw, err := client.DoJSON(c.Context(), http.MethodPost, path+"/review", payload, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "review %d on #%s: %s %s\n", res.Id, args[1], res.State, res.Url)
			return err
		},
	}
	cmd.Flags().StringVar(&event, "event", "", "approve, comment or request-changes")
	cmd.Flags().StringVar(&body, "body", "", "Review text (required for comment and request-changes)")
	cmd.Flags().StringVar(&headSHA, "head-sha", "", "Refuse the review unless this is the pull request's head commit")
	cmd.Flags().StringVar(&onBehalfOf, "on-behalf-of", "", "Who this is done for, recorded in Combine's audit log only")
	return cmd
}

func newUpstreamPRsMergeCmd(opts *cliOptions) *cobra.Command {
	var headSHA, method, title, message, onBehalfOf string
	var deleteBranch bool
	cmd := &cobra.Command{
		Use:   "merge <repo> <number> --head-sha <sha> [--method merge|squash|rebase] [--delete-branch]",
		Short: "Merge a pull request on the upstream forge (pr:merge on its target branch)",
		Long: `Merge a pull request on the upstream forge if its head is still --head-sha
(the full commit SHA you reviewed). Retrying a merge that went through succeeds
with already_merged. The method defaults to the first of merge, squash and rebase
the repository allows. --delete-branch deletes the source branch afterwards,
unless it is in a fork or is a base branch. Repositories that sync automatically
sync their base branch right after the merge. --on-behalf-of is recorded in
Combine's audit log only, never on the forge.`,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path, err := upstreamPRPath(args[0], args[1])
			if err != nil {
				return err
			}
			if headSHA == "" {
				return fmt.Errorf("--head-sha is required")
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			payload := map[string]any{"head_sha": headSHA}
			setIf(payload, "merge_method", method)
			setIf(payload, "commit_title", title)
			setIf(payload, "commit_message", message)
			setIf(payload, "on_behalf_of", onBehalfOf)
			if deleteBranch {
				payload["delete_branch"] = true
			}
			var res combinev1.MergeUpstreamPullRequestResponse
			raw, err := client.DoJSON(c.Context(), http.MethodPost, path+"/merge", payload, &res)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			out := c.OutOrStdout()
			verb := "merged"
			if res.AlreadyMerged {
				verb = "already merged"
			}
			how := ""
			if res.MergeMethod != "" {
				how = " (" + res.MergeMethod + ")"
			}
			_, _ = fmt.Fprintf(out, "%s #%s %s into %s%s as %s\n", res.Upstream, args[1], verb, res.TargetBranch, how, shortSHA(res.Sha))
			if res.BaseSynced {
				_, _ = fmt.Fprintf(out, "synced %s from upstream\n", res.TargetBranch)
			}
			if res.BranchDeleted {
				_, _ = fmt.Fprintln(out, "deleted the source branch")
			}
			if res.BranchDeleteWarning != "" {
				_, _ = fmt.Fprintln(out, "warning: "+res.BranchDeleteWarning)
			}
			if res.LocalBranchDeleted {
				_, _ = fmt.Fprintln(out, "deleted the local source branch")
			}
			for _, n := range res.LocalPullRequestsMerged {
				_, _ = fmt.Fprintf(out, "marked local pull request #%d merged\n", n)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&headSHA, "head-sha", "", "Full SHA of the reviewed head commit (required)")
	cmd.Flags().StringVar(&method, "method", "", "merge, squash or rebase (default: the repository's first allowed)")
	cmd.Flags().StringVar(&title, "title", "", "Commit title")
	cmd.Flags().StringVar(&message, "message", "", "Commit message")
	cmd.Flags().BoolVar(&deleteBranch, "delete-branch", false, "Delete the source branch after merging")
	cmd.Flags().StringVar(&onBehalfOf, "on-behalf-of", "", "Who this is done for, recorded in Combine's audit log only")
	return cmd
}

func newUpstreamPRsCloseCmd(opts *cliOptions) *cobra.Command {
	var comment, onBehalfOf string
	cmd := &cobra.Command{
		Use:   "close <repo> <number> [--comment ...]",
		Short: "Close a pull request on the upstream forge without merging (pr:write on its target branch)",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			path, err := upstreamPRPath(args[0], args[1])
			if err != nil {
				return err
			}
			client, err := opts.ciClient()
			if err != nil {
				return err
			}
			payload := map[string]any{}
			setIf(payload, "comment", comment)
			setIf(payload, "on_behalf_of", onBehalfOf)
			var p combinev1.UpstreamPullRequest
			raw, err := client.DoJSON(c.Context(), http.MethodPost, path+"/close", payload, &p)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "#%d %s: %s\n", p.Number, upstreamPRStatus(&p), p.Url)
			return err
		},
	}
	cmd.Flags().StringVar(&comment, "comment", "", "Comment to post before closing")
	cmd.Flags().StringVar(&onBehalfOf, "on-behalf-of", "", "Who this is done for, recorded in Combine's audit log only")
	return cmd
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
