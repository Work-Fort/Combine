package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// registerForgeTools registers the tools for a repository's settings on its
// upstream forge (GitHub). They never write to the forge.
func registerForgeTools(s *server.MCPServer, client *apiClient) {
	get := func(name, description, suffix string) {
		s.AddTool(
			mcp.NewTool(name,
				mcp.WithDescription(description),
				mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			),
			func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				repo, err := request.RequireString("repo")
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				body, status, err := client.do(ctx, "GET", fmt.Sprintf("/api/v1/repos/%s/forge%s", repo, suffix), nil)
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				return toolResult(body, status), nil
			},
		)
	}
	get("get_repo_forge", "Show a repository's live settings and branch rules on its upstream forge (GitHub). Fields the token may not see are listed as unknown.", "")
	get("get_repo_forge_desired", "Show the desired forge settings in force for a repository", "/desired")
	get("diff_repo_forge", "Compare a repository's desired forge settings with its forge, field by field (match, differs, unknown, missing, extra)", "/diff")
	get("list_repo_forge_history", "List the revisions of a repository's desired forge settings, newest first", "/history")

	s.AddTool(
		mcp.NewTool("set_repo_forge_desired",
			mcp.WithDescription("Store new desired forge settings for a repository (needs repo:forge_admin). Nothing is written to the forge. "+
				`settings is a JSON object: {"settings": {"default_branch", "description", "homepage", "topics", "merge_methods", "delete_branch_on_merge"}, `+
				`"branch_rules": [{"name", "targets", "require_pull_request", "required_approvals", "required_status_checks", "block_force_push", "block_deletion", "linear_history", "bypass_actors": [{"type", "id", "mode"}]}]}. `+
				"Omitted fields are not managed. Rules that would lock Combine out of branches it publishes to are refused. "+
				"Only super admins may change the bypass_actors of a rule on a trunk branch or override the lockout guard."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("settings", mcp.Required(), mcp.Description("Desired settings as a JSON object")),
			mcp.WithString("note", mcp.Description("Note recorded with the revision")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, err := request.RequireString("settings")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			var settings map[string]any
			if err := json.Unmarshal([]byte(raw), &settings); err != nil {
				return mcp.NewToolResultError("settings must be a JSON object: " + err.Error()), nil
			}
			payload := map[string]any{"settings": settings}
			if note := request.GetString("note", ""); note != "" {
				payload["note"] = note
			}
			body, status, err := client.do(ctx, "PUT", fmt.Sprintf("/api/v1/repos/%s/forge/desired", repo), payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)
}
