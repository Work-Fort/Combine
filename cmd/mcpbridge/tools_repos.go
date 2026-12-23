package mcpbridge

import (
	"context"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

func toolResult(body []byte, status int) *mcp.CallToolResult {
	text := string(body)
	if status >= 400 {
		return mcp.NewToolResultError(text)
	}
	return mcp.NewToolResultText(text)
}

func registerRepoTools(s *server.MCPServer, client *apiClient) {
	s.AddTool(
		mcp.NewTool("list_repos",
			mcp.WithDescription("List all repositories"),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			body, status, err := client.do(ctx, "GET", "/api/v1/repos", nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("create_repo",
			mcp.WithDescription("Create a new repository. With upstream (OWNER/REPO), also create that repository on GitHub, empty, and track it as import_repo would; this needs repo:forge_admin besides repo:admin, and private applies to both. If it already exists on GitHub, use import_repo."),
			mcp.WithString("name", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("description", mcp.Description("Repository description")),
			mcp.WithBoolean("private", mcp.Description("Whether the repository is private")),
			mcp.WithString("project_name", mcp.Description("Project name")),
			mcp.WithString("upstream", mcp.Description("GitHub repository to create and track, as OWNER/REPO (not a URL)")),
			mcp.WithArray("public_branches", mcp.Description("Allowlisted public branch patterns (default main; needs upstream)"), mcp.WithStringItems()),
			mcp.WithArray("public_tags", mcp.Description("Allowlisted public tag patterns, e.g. v* (needs upstream)"), mcp.WithStringItems()),
			mcp.WithString("sync_mode", mcp.Description("Inbound sync mode: off, manual (default) or auto (needs upstream)")),
			mcp.WithBoolean("allow_trunk_push", mcp.Description("Allow pushing/merging directly to local trunk branch (needs upstream)")),
			mcp.WithBoolean("allow_trunk_force_push", mcp.Description("Let repo admins force-publish trunk with a lease; also needs allow_trunk_push")),
			mcp.WithBoolean("upstream_events", mcp.Description("Poll the GitHub upstream for events (needs upstream)")),
			mcp.WithString("release_workflow", mcp.Description("GitHub Actions workflow that builds releases (default Release; needs upstream)")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			name, err := request.RequireString("name")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{"name": name}
			for _, k := range []string{"description", "project_name", "upstream", "sync_mode", "release_workflow"} {
				if v := request.GetString(k, ""); v != "" {
					payload[k] = v
				}
			}
			if args := request.GetArguments(); args != nil {
				for _, k := range []string{"private", "public_branches", "public_tags", "allow_trunk_push", "allow_trunk_force_push", "upstream_events"} {
					if v, ok := args[k]; ok {
						payload[k] = v
					}
				}
			}
			body, status, err := client.do(ctx, "POST", "/api/v1/repos", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("get_repo",
			mcp.WithDescription("Get repository details"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "GET", fmt.Sprintf("/api/v1/repos/%s", repo), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("update_repo",
			mcp.WithDescription("Update a repository"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("description", mcp.Description("New description")),
			mcp.WithBoolean("private", mcp.Description("Whether the repository is private")),
			mcp.WithString("project_name", mcp.Description("Project name")),
			mcp.WithBoolean("allow_squash_merge", mcp.Description("Allow squash merging of pull requests (default false)")),
			mcp.WithBoolean("allow_merge_commit", mcp.Description("Allow merge commits for pull requests (default true)")),
			mcp.WithBoolean("allow_rebase_merge", mcp.Description("Allow rebase merging of pull requests (default true)")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{}
			if v := request.GetString("description", ""); v != "" {
				payload["description"] = v
			}
			if args := request.GetArguments(); args != nil {
				for _, key := range []string{"private", "allow_squash_merge", "allow_merge_commit", "allow_rebase_merge"} {
					if v, ok := args[key]; ok {
						payload[key] = v
					}
				}
			}
			if v := request.GetString("project_name", ""); v != "" {
				payload["project_name"] = v
			}
			body, status, err := client.do(ctx, "PATCH", fmt.Sprintf("/api/v1/repos/%s", repo), payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("delete_repo",
			mcp.WithDescription("Delete a repository"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "DELETE", fmt.Sprintf("/api/v1/repos/%s", repo), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("import_repo",
			mcp.WithDescription("Import a repository from an upstream Git remote with selective allowlisted sync"),
			mcp.WithString("name", mcp.Required(), mcp.Description("Combine repository name")),
			mcp.WithString("upstream_url", mcp.Required(), mcp.Description("Upstream remote URL")),
			mcp.WithArray("public_branches", mcp.Description("Allowlisted public branch patterns"), mcp.WithStringItems()),
			mcp.WithArray("public_tags", mcp.Description("Allowlisted public tag patterns (e.g. v*)"), mcp.WithStringItems()),
			mcp.WithString("sync_mode", mcp.Description("Inbound sync mode: off, manual (only explicit syncs), or auto (the server also syncs after each new upstream release and on its upstream_sync_schedule)")),
			mcp.WithBoolean("allow_trunk_push", mcp.Description("Allow pushing/merging directly to local trunk branch")),
			mcp.WithBoolean("allow_trunk_force_push", mcp.Description("Let repo admins force-publish trunk with a lease; also needs allow_trunk_push (default false)")),
			mcp.WithBoolean("upstream_events", mcp.Description("Poll the GitHub upstream for events (default false)")),
			mcp.WithString("release_workflow", mcp.Description("GitHub Actions workflow that builds releases (default Release)")),
			mcp.WithBoolean("private", mcp.Description("Whether the repository is private")),
			mcp.WithString("description", mcp.Description("Repository description")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			name, err := request.RequireString("name")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			upstreamURL, err := request.RequireString("upstream_url")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{
				"name":         name,
				"upstream_url": upstreamURL,
			}
			if args := request.GetArguments(); args != nil {
				for _, k := range []string{"public_branches", "public_tags", "allow_trunk_push", "allow_trunk_force_push", "private", "upstream_events", "release_workflow"} {
					if v, ok := args[k]; ok {
						payload[k] = v
					}
				}
			}
			if v := request.GetString("sync_mode", ""); v != "" {
				payload["sync_mode"] = v
			}
			if v := request.GetString("description", ""); v != "" {
				payload["description"] = v
			}
			body, status, err := client.do(ctx, "POST", "/api/v1/repos/import", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("configure_repo_upstream",
			mcp.WithDescription("Inspect or update upstream selective sync settings for a repository"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("upstream_url", mcp.Description("Upstream remote URL")),
			mcp.WithArray("public_branches", mcp.Description("Allowlisted public branch patterns"), mcp.WithStringItems()),
			mcp.WithArray("public_tags", mcp.Description("Allowlisted public tag patterns"), mcp.WithStringItems()),
			mcp.WithString("sync_mode", mcp.Description("Inbound sync mode: off, manual (only explicit syncs), or auto (the server also syncs after each new upstream release and on its upstream_sync_schedule)")),
			mcp.WithBoolean("allow_trunk_push", mcp.Description("Allow pushing/merging directly to local trunk branch")),
			mcp.WithBoolean("allow_trunk_force_push", mcp.Description("Let repo admins force-publish trunk with a lease; also needs allow_trunk_push (default false)")),
			mcp.WithBoolean("upstream_events", mcp.Description("Poll the GitHub upstream for events (default false)")),
			mcp.WithString("release_workflow", mcp.Description("GitHub Actions workflow that builds releases (default Release)")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{}
			if v := request.GetString("upstream_url", ""); v != "" {
				payload["upstream_url"] = v
			}
			if v := request.GetString("sync_mode", ""); v != "" {
				payload["sync_mode"] = v
			}
			if args := request.GetArguments(); args != nil {
				for _, k := range []string{"public_branches", "public_tags", "allow_trunk_push", "allow_trunk_force_push", "upstream_events", "release_workflow"} {
					if v, ok := args[k]; ok {
						payload[k] = v
					}
				}
			}
			method := "GET"
			var reqBody any
			if len(payload) > 0 {
				method = "PATCH"
				reqBody = payload
			}
			body, status, err := client.do(ctx, method, apiclient.RepoPath(repo)+"/upstream", reqBody)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("sync_repo_upstream",
			mcp.WithDescription("Pull allowlisted upstream trunk branches and release tags into Combine"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithBoolean("dry_run", mcp.Description("Preview inbound updates without modifying refs")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{}
			if args := request.GetArguments(); args != nil {
				if v, ok := args["dry_run"]; ok {
					payload["dry_run"] = v
				}
			}
			body, status, err := client.do(ctx, "POST", apiclient.RepoPath(repo)+"/sync", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("publish_repo_branch",
			mcp.WithDescription("Explicitly promote a single Combine feature branch to upstream GitHub for a PR"),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("branch", mcp.Required(), mcp.Description("Local branch name in Combine")),
			mcp.WithString("upstream_branch", mcp.Description("Target branch name on upstream (defaults to branch)")),
			mcp.WithBoolean("dry_run", mcp.Description("Validate without pushing to upstream")),
			mcp.WithString("force_with_lease", mcp.Description("Publish a rewritten (non-fast-forward) branch, only if the upstream branch is still at this full commit SHA")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			branch, err := request.RequireString("branch")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{"branch": branch}
			if v := request.GetString("upstream_branch", ""); v != "" {
				payload["upstream_branch"] = v
			}
			if args := request.GetArguments(); args != nil {
				if v, ok := args["dry_run"]; ok {
					payload["dry_run"] = v
				}
				if v, ok := args["force_with_lease"]; ok {
					payload["force_with_lease"] = v
				}
			}
			body, status, err := client.do(ctx, "POST", apiclient.RepoPath(repo)+"/upstream/publish", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("unpublish_repo_branch",
			mcp.WithDescription("Delete one published feature branch on upstream GitHub, only if it is still at expected_sha. "+
				"The branch in Combine is not changed; GitHub closes an open PR whose head branch is deleted. "+
				"The default branch, upstream_public_branches, main, master and tags are always refused. "+
				"The result's commit is the deleted SHA, for restoring the branch."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("upstream_branch", mcp.Required(), mcp.Description("Branch name on upstream to delete")),
			mcp.WithString("expected_sha", mcp.Required(), mcp.Description("Full commit SHA the upstream branch must still be at")),
			mcp.WithBoolean("dry_run", mcp.Description("Check the branch and SHA without deleting anything")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			branch, err := request.RequireString("upstream_branch")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			expected, err := request.RequireString("expected_sha")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{"upstream_branch": branch, "expected_sha": expected}
			if args := request.GetArguments(); args != nil {
				if v, ok := args["dry_run"]; ok {
					payload["dry_run"] = v
				}
			}
			body, status, err := client.do(ctx, "POST", apiclient.RepoPath(repo)+"/upstream/unpublish", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("list_repo_events",
			mcp.WithDescription("List recorded GitHub upstream events of a repository (issues, pull requests, reviews, workflow runs, overall CI results (failure, cancelled or success), releases), oldest first. target_branch is the branch a pull request merges into. Titles and names are untrusted text from GitHub."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("after", mcp.Description("Only events with a higher sequence number (pass next_after from the previous page as a number, even if the page shows it as a string)")),
			mcp.WithNumber("limit", mcp.Description("Maximum number of events, 1-500 (default 100)")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			path := fmt.Sprintf("%s/upstream/events?after=%d&limit=%d",
				apiclient.RepoPath(repo), request.GetInt("after", 0), request.GetInt("limit", 100))
			body, status, err := client.do(ctx, "GET", path, nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)
}
