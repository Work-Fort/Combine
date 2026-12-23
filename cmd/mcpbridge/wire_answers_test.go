package mcpbridge

import (
	"net/http"
	"net/http/httptest"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// The tools hand on the Proto form of an answer as it is, and take the
// numbers of one, which are strings there, as arguments.
func TestToolsWithWireAnswers(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var answer []byte
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write(answer)
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	client := &apiClient{Client: c}
	registerIssueTools(s, client)
	registerPullRequestTools(s, client)
	registerCITools(s, client)
	registerUpstreamPRTools(s, client)

	for _, tc := range []struct {
		tool, arg, path string
		answer          proto.Message
	}{
		{"get_issue", "number", "/issues/7", &combinev1.Issue{Number: 7}},
		{"get_pull_request", "number", "/pulls/7", &combinev1.PullRequest{Number: 7}},
		{"get_ci_job_log", "job", "/ci/jobs/7/log", &combinev1.CiJobLog{Job: &combinev1.CiJob{Id: 7}}},
		{"rerun_ci_failed_jobs", "run", "/ci/runs/7/rerun-failed", &combinev1.CiCheck{RunId: 7}},
		{"combine_upstream_prs_get", "number", "/upstream/prs/7", &combinev1.UpstreamPullRequest{Number: 7}},
	} {
		if answer, err = wire.Marshal(tc.answer); err != nil {
			t.Fatal(err)
		}
		tool := s.GetTool(tc.tool)
		if tool == nil {
			t.Errorf("tool %s is not registered", tc.tool)
			continue
		}
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = tc.tool, map[string]any{"repo": "app", tc.arg: "7"}
		res, err := tool.Handler(t.Context(), req)
		if err != nil || res.IsError || len(res.Content) != 1 || path != "/api/v1/repos/app"+tc.path {
			t.Errorf("%s: %+v, %v (called %s)", tc.tool, res, err, path)
			continue
		}
		text, _ := res.Content[0].(mcp.TextContent)
		got := tc.answer.ProtoReflect().New().Interface()
		if err := wire.Unmarshal([]byte(text.Text), got); err != nil || !proto.Equal(got, tc.answer) {
			t.Errorf("%s = %s (%v)", tc.tool, text.Text, err)
		}
	}
}
