package mcpbridge

import (
	"context"
	"fmt"
	"net/url"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

func registerWebhookTools(s *server.MCPServer, client *apiClient) {
	s.AddTool(
		mcp.NewTool("list_webhooks",
			mcp.WithDescription("List webhooks for a repository, with their events, content type and format"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "GET", fmt.Sprintf("/api/v1/repos/%s/webhooks", repo), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("create_webhook",
			mcp.WithDescription("Create a webhook for a repository"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("url", mcp.Required(), mcp.Description("Webhook URL")),
			mcp.WithArray("events", mcp.Description("Events to trigger on"), mcp.WithStringItems()),
			mcp.WithString("content_type", mcp.Description("Content type (json or form)")),
			mcp.WithString("format", mcp.Description("Body format: legacy (default, Combine's own payload) or standard (Standard Webhooks body; needs content type json)"), mcp.Enum("legacy", "standard")),
			mcp.WithBoolean("active", mcp.Description("Whether the webhook is active")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			url, err := request.RequireString("url")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{"url": url}
			if args := request.GetArguments(); args != nil {
				if v, ok := args["events"]; ok {
					payload["events"] = v
				}
				if v, ok := args["active"]; ok {
					payload["active"] = v
				}
			}
			if v := request.GetString("content_type", ""); v != "" {
				payload["content_type"] = v
			}
			if v := request.GetString("format", ""); v != "" {
				payload["format"] = v
			}
			body, status, err := client.do(ctx, "POST", fmt.Sprintf("/api/v1/repos/%s/webhooks", repo), payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("delete_webhook",
			mcp.WithDescription("Delete a webhook"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("id", mcp.Required(), mcp.Description("Webhook ID")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			id, err := request.RequireInt("id")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "DELETE", fmt.Sprintf("/api/v1/repos/%s/webhooks/%d", repo, id), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("redeliver_webhook_delivery",
			mcp.WithDescription("Send a stored webhook delivery again: the same body, to the webhook's current URL, with a new delivery ID "+
				"and timestamp. Returns {delivery_id, redelivered_from, success, response_status, error}. Needs webhook:admin."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("id", mcp.Required(), mcp.Description("Webhook ID")),
			mcp.WithString("delivery_id", mcp.Required(), mcp.Description("ID of the stored delivery")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			delivery, err := request.RequireString("delivery_id")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return redeliver(ctx, client, request, url.PathEscape(delivery)+"/redeliver")
		},
	)

	s.AddTool(
		mcp.NewTool("redeliver_failed_webhook_deliveries",
			mcp.WithDescription("Send every failed delivery of a webhook since a time again, oldest first, except those already sent again. "+
				"One call sends at most 500. Returns {sent, skipped, failed, remaining}: failed ones failed again, and remaining ones "+
				"need another call. If the call times out, call it again to continue. Needs webhook:admin."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("id", mcp.Required(), mcp.Description("Webhook ID")),
			mcp.WithString("since", mcp.Required(), mcp.Description("RFC 3339 time, e.g. 2026-12-23T15:54:00Z")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			since, err := request.RequireString("since")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return redeliver(ctx, client, request, "redeliver?"+url.Values{"failed": {"true"}, "since": {since}}.Encode())
		},
	)
}

// redeliver posts to path under the deliveries of the webhook in request.
func redeliver(ctx context.Context, client *apiClient, request mcp.CallToolRequest, path string) (*mcp.CallToolResult, error) {
	repo, err := request.RequireString("repo")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	id, err := request.RequireInt("id")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	body, status, err := client.do(ctx, "POST", fmt.Sprintf("%s/webhooks/%d/deliveries/%s", apiclient.RepoPath(repo), id, path), nil)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return toolResult(body, status), nil
}
