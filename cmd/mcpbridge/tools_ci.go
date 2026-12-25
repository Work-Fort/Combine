package mcpbridge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// registerCITools registers the tools for CI results on a repository's
// upstream forge (GitHub): checks, job logs, re-runs of failed jobs,
// starting workflows and cancelling their runs.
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
				"full=true returns the whole log (its last 5 MiB). truncated is only there when true. Needs repo:read."),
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
				"The server setting ci_max_reruns limits the re-runs per head commit (default 2); runs in progress are refused. Needs repo:write."),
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

	s.AddTool(
		mcp.NewTool("cancel_ci_run",
			mcp.WithDescription("Cancel a workflow run on a repository's upstream forge (GitHub). Returns {repo, run_id, force} once the "+
				"forge accepted it; the run stops some time later. Finished runs are refused. Needs repo:write."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithNumber("run", mcp.Required(), mcp.Description("Workflow run ID, from list_ci_checks")),
			mcp.WithBoolean("force", mcp.Description("Force-cancel a run that ignores a normal cancel (default false)")),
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
			path := fmt.Sprintf("%s/ci/runs/%d/cancel", apiclient.RepoPath(repo), run)
			if request.GetBool("force", false) {
				path += "?force=true"
			}
			body, status, err := client.do(ctx, "POST", path, nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("dispatch_ci_workflow",
			mcp.WithDescription("Start a workflow that has a workflow_dispatch trigger on a repository's upstream forge (GitHub). "+
				"Returns {repo, workflow, ref, run_id, html_url}; without run_id the workflow was started but its run could not be "+
				"identified (see note), so do not start it again. Needs repo:write."),
			mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name")),
			mcp.WithString("workflow", mcp.Required(), mcp.Description("Workflow file name, e.g. check.yml")),
			mcp.WithString("ref", mcp.Description("Branch or tag to run on (default: the upstream's default branch). With repo:write for some branches only, it must be one of them")),
			mcp.WithObject("inputs", mcp.Description("Workflow inputs by name; values are strings, numbers or booleans"),
				mcp.AdditionalProperties(true)),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			workflow, err := request.RequireString("workflow")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if workflow == "" || strings.Contains(workflow, "/") {
				return mcp.NewToolResultError("workflow must be a file name only, e.g. check.yml"), nil
			}
			payload := map[string]any{}
			if ref := request.GetString("ref", ""); ref != "" {
				payload["ref"] = ref
			}
			if inputs, ok := request.GetArguments()["inputs"]; ok && inputs != nil {
				payload["inputs"] = inputs
			}
			body, status, err := client.do(ctx, "POST", apiclient.RepoPath(repo)+"/ci/workflows/"+url.PathEscape(workflow)+"/dispatch", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)
}
