package mcpbridge

import (
	"context"
	"net/url"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func registerSettingTools(s *server.MCPServer, client *apiClient) {
	s.AddTool(
		mcp.NewTool("list_settings",
			mcp.WithDescription("List the server settings, under \"settings\", with their values, types and where each value comes from: database, flag, environment, config_file or default. Requires policy:admin"),
		),
		func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			body, status, err := client.do(ctx, "GET", "/api/v1/settings", nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("update_setting",
			mcp.WithDescription("Change a server setting in the database. Applies without a restart. Requires policy:admin"),
			mcp.WithString("key", mcp.Required(), mcp.Description("Setting key, e.g. git_maintenance_schedule")),
			mcp.WithString("value", mcp.Required(), mcp.Description("New value, always as a string, e.g. \"4\" or \"@every 30m\"")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			key, err := request.RequireString("key")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			value, err := request.RequireString("value")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "PUT", "/api/v1/settings/"+url.PathEscape(key), map[string]string{"value": value})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("list_setting_changes",
			mcp.WithDescription("List server setting changes, under \"changes\", and who made them, newest first. Requires policy:admin"),
		),
		func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			body, status, err := client.do(ctx, "GET", "/api/v1/settings/changes", nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)
}
