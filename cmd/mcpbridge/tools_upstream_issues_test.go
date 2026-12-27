package mcpbridge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

func TestUpstreamIssueTools(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var last string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		last = r.Method + " " + r.URL.RequestURI() + " " + string(data)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	registerUpstreamIssueTools(s, &apiClient{Client: c})
	invoke := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		tool := s.GetTool("combine_upstream_issues_" + name)
		if tool == nil {
			t.Fatalf("tool %s is not registered", name)
		}
		var req mcp.CallToolRequest
		args["repo"] = "org/app"
		req.Params.Arguments = args
		last = ""
		res, err := tool.Handler(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	const base = "/api/v1/repos/org/app/upstream/issues"
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"list", map[string]any{}, "GET " + base + " "},
		{"list", map[string]any{"state": "all", "limit": 5, "cursor": "2.7"}, "GET " + base + "?cursor=2.7&limit=5&state=all "},
		{"get", map[string]any{"number": 7}, "GET " + base + "/7 "},
		{"comment", map[string]any{"number": 7, "body": "Hi"}, "POST " + base + `/7/comments {"body":"Hi"}`},
		{"close", map[string]any{"number": 7, "reason": "not_planned", "on_behalf_of": "lead"}, "POST " + base + `/7/close {"reason":"not_planned","on_behalf_of":"lead"}`},
		{"reopen", map[string]any{"number": 7, "comment": "Again"}, "POST " + base + `/7/reopen {"comment":"Again"}`},
		{"reopen", map[string]any{"number": 7}, "POST " + base + `/7/reopen {}`},
	} {
		if res := invoke(tc.tool, tc.args); res.IsError || last != tc.want {
			t.Errorf("%s %v called %q, want %q (%+v)", tc.tool, tc.args, last, tc.want, res)
		}
	}
	for tool, args := range map[string]map[string]any{"get": {"number": 0}, "comment": {"number": 7}, "close": {}} {
		if res := invoke(tool, args); !res.IsError || last != "" {
			t.Errorf("%s %v reached the API: %q", tool, args, last)
		}
	}
	status = http.StatusFailedDependency
	if res := invoke("close", map[string]any{"number": 7}); !res.IsError {
		t.Error("a 424 answer is not a tool error")
	}
}
