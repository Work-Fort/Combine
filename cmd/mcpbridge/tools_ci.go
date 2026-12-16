package mcpbridge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// registerCITools registers the tools for CI results on a repository's
// upstream forge (GitHub): checks, job logs and re-runs of failed jobs.
func registerCITools(s *server.MCPServer, client *apiClient) {
	s.AddTool(
		mcp.NewTool("list_ci_checks",
			mcp.WithDescription("List the latest CI checks of a pull request or commit on a repository's upstream forge (GitHub), "+
				"with each check's state, run_id and job_id, and a summary. Give exactly one of pr or sha. Needs repo:read."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("pr", mcp.Description("Pull request number on the forge")),
			mcp.WithString("sha", mcp.Description("Commit SHA")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			pr, sha := request.GetInt("pr", 0), request.GetString("sha", "")
			if (pr == 0) == (sha == "") {
				return mcp.NewToolResultError("give exactly one of pr or sha"), nil
			}
			q := url.Values{}
			if pr != 0 {
				q.Set("pr", strconv.Itoa(pr))
			} else {
				q.Set("sha", sha)
			}
			body, status, err := client.do(ctx, "GET", apiclient.RepoPath(repo)+"/ci/checks?"+q.Encode(), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("get_ci_job_log",
			mcp.WithDescription("Read a CI job's log on a repository's upstream forge (GitHub), as JSON {job, steps, log, excerpt, truncated}. "+
				"By default log holds only the failed steps, cut to the failing lines (--- FAIL, FAIL, panic, DATA RACE, error) with 15 lines "+
				"of context, without ANSI codes and timestamps, at most 64 KiB; excerpt is at most 40 lines that best explain the failure. "+
				"full=true returns the whole log (its last 5 MiB). Needs repo:read."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("job", mcp.Required(), mcp.Description("Job ID, from list_ci_checks")),
			mcp.WithBoolean("full", mcp.Description("Return the whole log")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			job, err := request.RequireInt("job")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			path := fmt.Sprintf("%s/ci/jobs/%d/log", apiclient.RepoPath(repo), job)
			if request.GetBool("full", false) {
				path += "?full=true"
			}
			body, status, err := client.DoWithHeaders(ctx, "GET", path, nil, http.Header{"Accept": {"application/json"}})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("rerun_ci_failed_jobs",
			mcp.WithDescription("Re-run the failed jobs of a finished workflow run on a repository's upstream forge (GitHub). "+
				"At most 2 re-runs per head commit; runs in progress are refused. Needs repo:write."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("run", mcp.Required(), mcp.Description("Workflow run ID, from list_ci_checks")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			run, err := request.RequireInt("run")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			body, status, err := client.do(ctx, "POST", fmt.Sprintf("%s/ci/runs/%d/rerun-failed", apiclient.RepoPath(repo), run), nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)
}
