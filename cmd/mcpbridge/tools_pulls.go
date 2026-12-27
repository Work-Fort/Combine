package mcpbridge

import (
	"context"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func registerPullRequestTools(s *server.MCPServer, client *apiClient) {
	s.AddTool(
		mcp.NewTool("list_pull_requests",
			mcp.WithDescription("List pull requests for a repository"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "GET", fmt.Sprintf("/api/v1/repos/%s/pulls", repo), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("create_pull_request",
			mcp.WithDescription("Create a pull request"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("title", mcp.Required(), mcp.Description("PR title")),
			mcp.WithString("source_branch", mcp.Description("Source branch (or head)")),
			mcp.WithString("target_branch", mcp.Description("Target branch (or base)")),
			mcp.WithString("head", mcp.Description("Legacy alias for source_branch")),
			mcp.WithString("base", mcp.Description("Legacy alias for target_branch")),
			mcp.WithString("body", mcp.Description("PR body")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			title, err := request.RequireString("title")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			head := request.GetString("source_branch", "")
			if head == "" {
				head = request.GetString("head", "")
			}
			if head == "" {
				return mcp.NewToolResultError("required argument \"source_branch\" (or \"head\") not set"), nil
			}
			base := request.GetString("target_branch", "")
			if base == "" {
				base = request.GetString("base", "")
			}
			if base == "" {
				return mcp.NewToolResultError("required argument \"target_branch\" (or \"base\") not set"), nil
			}
			payload := map[string]any{
				"title":         title,
				"source_branch": head,
				"target_branch": base,
			}
			if v := request.GetString("body", ""); v != "" {
				payload["body"] = v
			}
			body, status, err := client.do(ctx, "POST", fmt.Sprintf("/api/v1/repos/%s/pulls", repo), payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("get_pull_request",
			mcp.WithDescription("Get pull request details"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("number", mcp.Required(), mcp.Description("PR number")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			number, err := request.RequireInt("number")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "GET", fmt.Sprintf("/api/v1/repos/%s/pulls/%d", repo, number), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("update_pull_request",
			mcp.WithDescription("Update a pull request"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("number", mcp.Required(), mcp.Description("PR number")),
			mcp.WithString("title", mcp.Description("New title")),
			mcp.WithString("body", mcp.Description("New body")),
			mcp.WithString("status", mcp.Description("New status")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			number, err := request.RequireInt("number")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{}
			if v := request.GetString("title", ""); v != "" {
				payload["title"] = v
			}
			if v := request.GetString("body", ""); v != "" {
				payload["body"] = v
			}
			if v := request.GetString("status", ""); v != "" {
				payload["status"] = v
			}
			body, status, err := client.do(ctx, "PATCH", fmt.Sprintf("/api/v1/repos/%s/pulls/%d", repo, number), payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("merge_pull_request",
			mcp.WithDescription("Merge a pull request"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("number", mcp.Required(), mcp.Description("PR number")),
			mcp.WithString("merge_method", mcp.Description("Merge method: merge, squash, rebase")),
			mcp.WithString("strategy", mcp.Description("Legacy alias for merge_method")),
			mcp.WithString("message", mcp.Description("Optional merge commit message")),
			mcp.WithString("expected_head_sha", mcp.Description("Full commit SHA the source branch must be at")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			number, err := request.RequireInt("number")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{}
			if v := request.GetString("merge_method", ""); v != "" {
				payload["merge_method"] = v
			} else if v := request.GetString("strategy", ""); v != "" {
				payload["merge_method"] = v
			}
			if v := request.GetString("message", ""); v != "" {
				payload["message"] = v
			}
			if v := request.GetString("expected_head_sha", ""); v != "" {
				payload["expected_head_sha"] = v
			}
			body, status, err := client.do(ctx, "POST", fmt.Sprintf("/api/v1/repos/%s/pulls/%d/merge", repo, number), payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("get_pull_request_diff",
			mcp.WithDescription("Get the diff for a pull request"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("number", mcp.Required(), mcp.Description("PR number")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			number, err := request.RequireInt("number")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "GET", fmt.Sprintf("/api/v1/repos/%s/pulls/%d/diff", repo, number), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("list_pull_request_files",
			mcp.WithDescription("List files changed in a pull request"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("number", mcp.Required(), mcp.Description("PR number")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			number, err := request.RequireInt("number")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "GET", fmt.Sprintf("/api/v1/repos/%s/pulls/%d/files", repo, number), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("submit_review",
			mcp.WithDescription("Submit a review on a pull request"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("number", mcp.Required(), mcp.Description("PR number")),
			mcp.WithString("state", mcp.Description("Review state: approved, changes_requested, commented")),
			mcp.WithString("event", mcp.Description("Legacy alias for state: approve, request_changes, comment")),
			mcp.WithString("body", mcp.Description("Review body")),
			mcp.WithArray("comments", mcp.Description("Line-level review comments")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			number, err := request.RequireInt("number")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			state := request.GetString("state", "")
			if state == "" {
				state = request.GetString("event", "")
			}
			switch strings.ToLower(strings.TrimSpace(state)) {
			case "approve":
				state = "approved"
			case "request_changes":
				state = "changes_requested"
			case "comment":
				state = "commented"
			}
			if state == "" {
				return mcp.NewToolResultError("required argument \"state\" (or \"event\") not set"), nil
			}
			payload := map[string]any{"state": state}
			if v := request.GetString("body", ""); v != "" {
				payload["body"] = v
			}
			if args := request.GetArguments(); args != nil {
				if v, ok := args["comments"]; ok {
					payload["comments"] = v
				}
			}
			body, status, err := client.do(ctx, "POST", fmt.Sprintf("/api/v1/repos/%s/pulls/%d/reviews", repo, number), payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)
}
