package mcpbridge

import (
	"context"
	"fmt"
	"net/url"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// registerUpstreamPRTools registers the tools for pull requests on a
// repository's upstream forge (GitHub).
func registerUpstreamPRTools(s *server.MCPServer, client *apiClient) {
	repoArg := mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name in Combine"))
	numberArg := mcp.WithNumber("number", mcp.Required(), mcp.Description("Pull request number on the upstream forge"))
	onBehalfOfArg := mcp.WithString("on_behalf_of", mcp.Description("Who this is done for; recorded in Combine's audit log only, never on the forge"))

	s.AddTool(
		mcp.NewTool("combine_upstream_prs_list",
			mcp.WithDescription("List pull requests on a repository's upstream forge (GitHub), e.g. Dependabot or external contributions, "+
				"with number, state, draft, author, source/target branch and head_sha. Needs pr:read."),
			repoArg,
			mcp.WithString("state", mcp.Description("open (default), closed or all"), mcp.Enum("open", "closed", "all")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			path := apiclient.RepoPath(repo) + "/upstream/prs"
			if state := request.GetString("state", ""); state != "" {
				path += "?" + url.Values{"state": {state}}.Encode()
			}
			body, status, err := client.do(ctx, "GET", path, nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_prs_get",
			mcp.WithDescription("Get a pull request on a repository's upstream forge (GitHub): state, merged, draft, author, "+
				"source/target branch, head_sha (pass it to review/merge), head_repo (forks), mergeable and URL. Needs pr:read."),
			repoArg, numberArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamPRPath(request)
			if errRes != nil {
				return errRes, nil
			}
			body, status, err := client.do(ctx, "GET", path, nil)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_prs_update",
			mcp.WithDescription("Change the base branch, title or body of a pull request on a repository's upstream forge (GitHub). "+
				"At least one is required; the others stay as they are. Returns the changed pull request. "+
				"Needs pr:write on the target branch and, with base, on the new base branch too."),
			repoArg, numberArg,
			mcp.WithString("base", mcp.Description("New base (target) branch")),
			mcp.WithString("title", mcp.Description("New title")),
			mcp.WithString("body", mcp.Description("New body, verbatim; empty clears it")),
			onBehalfOfArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamPRPath(request)
			if errRes != nil {
				return errRes, nil
			}
			req := &combinev1.PatchUpstreamPullRequestRequest{OnBehalfOf: request.GetString("on_behalf_of", "")}
			for key, field := range map[string]**string{"base": &req.Base, "title": &req.Title, "body": &req.Body} {
				if v, ok := request.GetArguments()[key]; ok && v != nil {
					text, ok := v.(string)
					if !ok {
						return mcp.NewToolResultError(key + " must be a string"), nil
					}
					*field = &text
				}
			}
			if req.Base == nil && req.Title == nil && req.Body == nil {
				return mcp.NewToolResultError("base, title or body is required"), nil
			}
			body, status, err := client.do(ctx, "PATCH", path, req)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_prs_review",
			mcp.WithDescription("Submit a review on a pull request on a repository's upstream forge (GitHub). "+
				"COMMENT and REQUEST_CHANGES need a body. head_sha, if given, must be the pull request's head (409 head_sha_mismatch otherwise). "+
				"Needs pr:write on the target branch."),
			repoArg, numberArg,
			mcp.WithString("event", mcp.Required(), mcp.Description("APPROVE, COMMENT or REQUEST_CHANGES"), mcp.Enum("APPROVE", "COMMENT", "REQUEST_CHANGES")),
			mcp.WithString("body", mcp.Description("Review text, posted verbatim")),
			mcp.WithString("head_sha", mcp.Description("Head commit that was reviewed")),
			onBehalfOfArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamPRPath(request)
			if errRes != nil {
				return errRes, nil
			}
			event, err := request.RequireString("event")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{"event": event}
			copyStrings(request, payload, "body", "head_sha", "on_behalf_of")
			body, status, err := client.do(ctx, "POST", path+"/review", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_prs_merge",
			mcp.WithDescription("Merge a pull request on a repository's upstream forge (GitHub) if its head is still head_sha "+
				"(409 head_sha_mismatch otherwise). Retrying a merge that went through returns already_merged=true. "+
				"merge_method defaults to the repository's first allowed of merge, squash, rebase. delete_branch deletes the source branch "+
				"unless it is in a fork or a base branch (failures only set branch_delete_warning), and its local copy if still at the merged head "+
				"(local_branch_deleted). Open local pull requests of the same branches whose source branch is at the merged head are marked merged "+
				"(local_pull_requests_merged). Repositories in auto sync mode sync their "+
				"base branch right after (base_synced). Needs pr:merge on the target branch."),
			repoArg, numberArg,
			mcp.WithString("head_sha", mcp.Required(), mcp.Description("Full SHA of the reviewed head commit")),
			mcp.WithString("merge_method", mcp.Description("merge, squash or rebase"), mcp.Enum("merge", "squash", "rebase")),
			mcp.WithString("commit_title", mcp.Description("Commit title")),
			mcp.WithString("commit_message", mcp.Description("Commit message")),
			mcp.WithBoolean("delete_branch", mcp.Description("Delete the source branch after merging")),
			onBehalfOfArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamPRPath(request)
			if errRes != nil {
				return errRes, nil
			}
			head, err := request.RequireString("head_sha")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload := map[string]any{"head_sha": head}
			copyStrings(request, payload, "merge_method", "commit_title", "commit_message", "on_behalf_of")
			if request.GetBool("delete_branch", false) {
				payload["delete_branch"] = true
			}
			body, status, err := client.do(ctx, "POST", path+"/merge", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_prs_close",
			mcp.WithDescription("Close a pull request on a repository's upstream forge (GitHub) without merging, posting comment first if given. "+
				"Merged pull requests are refused (409 already_merged). Needs pr:write on the target branch."),
			repoArg, numberArg,
			mcp.WithString("comment", mcp.Description("Comment to post before closing, verbatim")),
			onBehalfOfArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamPRPath(request)
			if errRes != nil {
				return errRes, nil
			}
			payload := map[string]any{}
			copyStrings(request, payload, "comment", "on_behalf_of")
			body, status, err := client.do(ctx, "POST", path+"/close", payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return toolResult(body, status), nil
		},
	)
}

// upstreamPRPath is the API path of the pull request a tool call names.
func upstreamPRPath(request mcp.CallToolRequest) (string, *mcp.CallToolResult) {
	repo, err := request.RequireString("repo")
	if err != nil {
		return "", mcp.NewToolResultError(err.Error())
	}
	number, err := request.RequireInt("number")
	if err != nil {
		return "", mcp.NewToolResultError(err.Error())
	}
	if number <= 0 {
		return "", mcp.NewToolResultError("number must be a positive pull request number")
	}
	return fmt.Sprintf("%s/upstream/prs/%d", apiclient.RepoPath(repo), number), nil
}

// copyStrings copies the non-empty string arguments keys into payload.
func copyStrings(request mcp.CallToolRequest, payload map[string]any, keys ...string) {
	for _, k := range keys {
		if v := request.GetString(k, ""); v != "" {
			payload[k] = v
		}
	}
}
