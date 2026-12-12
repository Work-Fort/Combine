package cli

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

type reviewCommentPayload struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side,omitempty"`
	Body string `json:"body"`
}

type reviewItem struct {
	ID        int64                  `json:"id"`
	Author    identityRef            `json:"author"`
	State     string                 `json:"state"`
	Body      string                 `json:"body"`
	Comments  []reviewCommentPayload `json:"comments"`
	CreatedAt time.Time              `json:"created_at"`
}

// NewReviewsCmd returns the Bash-first `combine reviews` command group.
func NewReviewsCmd() *cobra.Command {
	opts := &cliOptions{}

	reviewsCmd := &cobra.Command{
		Use:   "reviews",
		Short: "Inspect and submit pull request reviews",
		Long:  "List reviews or submit an approval, change request, or comment review on a pull request.",
	}
	opts.bindPersistentFlags(reviewsCmd)

	reviewsCmd.AddCommand(
		newReviewsListCmd(opts),
		newReviewsSubmitCmd(opts),
	)
	return reviewsCmd
}

func newReviewsListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list <repo> <pr-number>",
		Short: "List reviews on a pull request",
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
			var items []reviewItem
			reqPath := fmt.Sprintf("%s/pulls/%d/reviews", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodGet, reqPath, nil, &items)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tSTATE\tAUTHOR\tCOMMENTS\tBODY")
			for _, it := range items {
				_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%s\n",
					it.ID, it.State, it.Author.Username, len(it.Comments), oneLine(it.Body, 70))
			}
			return tw.Flush()
		},
	}
}

func newReviewsSubmitCmd(opts *cliOptions) *cobra.Command {
	var state, body, bodyFile string
	var inlineComments []string

	submitCmd := &cobra.Command{
		Use:   "submit <repo> <pr-number>",
		Short: "Submit a review on a pull request",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			num, err := parsePositiveNumber(args[1], "pull request number")
			if err != nil {
				return err
			}
			switch state {
			case "approved", "changes_requested", "commented":
			default:
				return fmt.Errorf("--state must be one of approved, changes_requested, commented (got %q)", state)
			}
			resolvedBody, err := readBody(body, bodyFile, c.InOrStdin())
			if err != nil {
				return err
			}

			var parsedComments []reviewCommentPayload
			for _, raw := range inlineComments {
				rc, err := parseInlineComment(raw)
				if err != nil {
					return err
				}
				parsedComments = append(parsedComments, rc)
			}

			payload := map[string]any{"state": state}
			if resolvedBody != "" {
				payload["body"] = resolvedBody
			}
			if len(parsedComments) > 0 {
				payload["comments"] = parsedComments
			}

			client, err := opts.client()
			if err != nil {
				return err
			}
			var item reviewItem
			reqPath := fmt.Sprintf("%s/pulls/%d/reviews", apiclient.RepoPath(args[0]), num)
			raw, err := client.DoJSON(c.Context(), http.MethodPost, reqPath, payload, &item)
			if err != nil {
				return err
			}
			if opts.jsonOut {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "submitted %s review #%d on PR #%d\n", item.State, item.ID, num)
			return err
		},
	}
	submitCmd.Flags().StringVar(&state, "state", "", "Review state: approved, changes_requested, commented (required)")
	submitCmd.Flags().StringVar(&body, "body", "", "Review summary body")
	submitCmd.Flags().StringVar(&bodyFile, "body-file", "", "Read review body from file (or - for stdin)")
	submitCmd.Flags().StringArrayVar(&inlineComments, "comment", nil, "Inline comment formatted as path:line[:left|right]:body")
	return submitCmd
}

// parseInlineComment parses "path:line[:side]:body".
func parseInlineComment(raw string) (reviewCommentPayload, error) {
	parts := strings.SplitN(raw, ":", 4)
	if len(parts) < 3 {
		return reviewCommentPayload{}, fmt.Errorf("invalid --comment %q (expected path:line[:left|right]:body)", raw)
	}
	line, err := strconv.Atoi(parts[1])
	if err != nil || line <= 0 {
		return reviewCommentPayload{}, fmt.Errorf("invalid line number in --comment %q", raw)
	}

	side := "right"
	var body string
	if len(parts) == 3 {
		body = parts[2]
	} else {
		switch parts[2] {
		case "left", "right":
			side = parts[2]
			body = parts[3]
		default:
			// Treat parts[2]+":"+parts[3] as body containing a colon when side omitted.
			body = parts[2] + ":" + parts[3]
		}
	}
	if strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(body) == "" {
		return reviewCommentPayload{}, fmt.Errorf("invalid --comment %q: path and body must be non-empty", raw)
	}
	return reviewCommentPayload{
		Path: parts[0],
		Line: line,
		Side: side,
		Body: body,
	}, nil
}
