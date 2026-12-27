package mcpbridge

import (
	"context"
	"fmt"
	"net/url"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// registerUpstreamIssueTools registers the tools for issues on a repository's
// upstream forge (GitHub).
func registerUpstreamIssueTools(s *server.MCPServer, client *apiClient) {
	repoArg := mcp.WithString("repo", mcp.Required(), mcp.Description("Repository name in Combine"))
	numberArg := mcp.WithNumber("number", mcp.Required(), mcp.Description("Issue number on the upstream forge"))
	onBehalfOfArg := mcp.WithString("on_behalf_of", mcp.Description("Who this is done for; recorded in Combine's audit log only, never on the forge"))

	call := func(ctx context.Context, method, path string, payload any) (*mcp.CallToolResult, error) {
		body, status, err := client.do(ctx, method, path, payload)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return toolResult(body, status), nil
	}

	s.AddTool(
		mcp.NewTool("combine_upstream_issues_list",
			mcp.WithDescription("List issues on a repository's upstream forge (GitHub), newest first, without pull requests and comments. "+
				"If next_cursor is set, more follow: pass it as cursor. A page may hold fewer issues than limit and still have a next one. Needs issue:read."),
			repoArg,
			mcp.WithString("state", mcp.Description("open (default), closed or all"), mcp.Enum("open", "closed", "all")),
			mcp.WithNumber("limit", mcp.Description("Most issues to return, 1 to 100 (default 30)")),
			mcp.WithString("cursor", mcp.Description("next_cursor of the page before")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			repo, err := request.RequireString("repo")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			q := url.Values{}
			for _, k := range []string{"state", "cursor"} {
				if v := request.GetString(k, ""); v != "" {
					q.Set(k, v)
				}
			}
			if limit := request.GetInt("limit", 0); limit != 0 {
				q.Set("limit", strconv.Itoa(limit))
			}
			path := apiclient.RepoPath(repo) + "/upstream/issues"
			if enc := q.Encode(); enc != "" {
				path += "?" + enc
			}
			return call(ctx, "GET", path, nil)
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_issues_get",
			mcp.WithDescription("Get an issue on a repository's upstream forge (GitHub) with its comments, oldest first: at most 500, "+
				"while comments_count counts all. Needs issue:read."),
			repoArg, numberArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamIssuePath(request)
			if errRes != nil {
				return errRes, nil
			}
			return call(ctx, "GET", path, nil)
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_issues_comment",
			mcp.WithDescription("Comment on an issue on a repository's upstream forge (GitHub). Needs issue:write."),
			repoArg, numberArg,
			mcp.WithString("body", mcp.Required(), mcp.Description("Comment text, posted verbatim")),
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamIssuePath(request)
			if errRes != nil {
				return errRes, nil
			}
			body, err := request.RequireString("body")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return call(ctx, "POST", path+"/comments", &combinev1.CommentUpstreamIssueRequest{Body: body})
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_issues_close",
			mcp.WithDescription("Close an issue on a repository's upstream forge (GitHub), posting comment first if given. "+
				"Closing a closed issue succeeds. Needs issue:write."),
			repoArg, numberArg,
			mcp.WithString("comment", mcp.Description("Comment to post before closing, verbatim")),
			mcp.WithString("reason", mcp.Description("completed (GitHub's default) or not_planned"), mcp.Enum("completed", "not_planned")),
			onBehalfOfArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamIssuePath(request)
			if errRes != nil {
				return errRes, nil
			}
			return call(ctx, "POST", path+"/close", &combinev1.CloseUpstreamIssueRequest{
				Comment: request.GetString("comment", ""), Reason: request.GetString("reason", ""), OnBehalfOf: request.GetString("on_behalf_of", ""),
			})
		},
	)

	s.AddTool(
		mcp.NewTool("combine_upstream_issues_reopen",
			mcp.WithDescription("Reopen an issue on a repository's upstream forge (GitHub), posting comment first if given. "+
				"Reopening an open issue succeeds. Needs issue:write."),
			repoArg, numberArg,
			mcp.WithString("comment", mcp.Description("Comment to post before reopening, verbatim")),
			onBehalfOfArg,
		),
		func(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			path, errRes := upstreamIssuePath(request)
			if errRes != nil {
				return errRes, nil
			}
			return call(ctx, "POST", path+"/reopen", &combinev1.ReopenUpstreamIssueRequest{
				Comment: request.GetString("comment", ""), OnBehalfOf: request.GetString("on_behalf_of", ""),
			})
		},
	)
}

// upstreamIssuePath is the API path of the upstream issue a tool call names.
func upstreamIssuePath(request mcp.CallToolRequest) (string, *mcp.CallToolResult) {
	repo, err := request.RequireString("repo")
	if err != nil {
		return "", mcp.NewToolResultError(err.Error())
	}
	number, err := request.RequireInt("number")
	if err != nil {
		return "", mcp.NewToolResultError(err.Error())
	}
	if number <= 0 {
		return "", mcp.NewToolResultError("number must be a positive issue number")
	}
	return fmt.Sprintf("%s/upstream/issues/%d", apiclient.RepoPath(repo), number), nil
}
