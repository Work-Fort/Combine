package mcpbridge

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

func TestUpstreamPRTools(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	type call struct {
		method, path string
		body         map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{method: r.Method, path: r.URL.RequestURI()}
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			if err := json.Unmarshal(data, &c.body); err != nil {
				t.Error(err)
			}
		}
		calls = append(calls, c)
		if strings.HasSuffix(r.URL.Path, "/merge") && c.body["head_sha"] == "bad" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"head_sha_mismatch","error":"mismatch"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	registerUpstreamPRTools(s, &apiClient{Client: c})

	invoke := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		tool := s.GetTool(name)
		if tool == nil {
			t.Fatalf("tool %s is not registered", name)
		}
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = name, args
		res, err := tool.Handler(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	last := func() call { return calls[len(calls)-1] }

	if res := invoke("combine_upstream_prs_list", map[string]any{"repo": "org/app", "state": "all"}); res.IsError || last().path != "/api/v1/repos/org/app/upstream/prs?state=all" {
		t.Errorf("list: %+v %+v", res, last())
	}
	if res := invoke("combine_upstream_prs_get", map[string]any{"repo": "org/app", "number": 7}); res.IsError || last().path != "/api/v1/repos/org/app/upstream/prs/7" {
		t.Errorf("get: %+v %+v", res, last())
	}
	if res := invoke("combine_upstream_prs_get", map[string]any{"repo": "org/app", "number": 0}); !res.IsError {
		t.Error("get of PR 0 succeeded")
	}
	invoke("combine_upstream_prs_update", map[string]any{"repo": "org/app", "number": 7, "base": "master", "body": "", "on_behalf_of": "lead"})
	c7 := last()
	_, hasTitle := c7.body["title"]
	if text, ok := c7.body["body"].(string); c7.method != "PATCH" || c7.path != "/api/v1/repos/org/app/upstream/prs/7" || c7.body["base"] != "master" ||
		!ok || text != "" || c7.body["on_behalf_of"] != "lead" || hasTitle {
		t.Errorf("update: %+v", c7)
	}
	sent := len(calls)
	for _, args := range []map[string]any{{"repo": "org/app", "number": 7}, {"repo": "org/app", "number": 7, "title": 3}} {
		if res := invoke("combine_upstream_prs_update", args); !res.IsError || len(calls) != sent {
			t.Errorf("update with %v reached the API", args)
		}
	}
	invoke("combine_upstream_prs_review", map[string]any{"repo": "org/app", "number": 7, "event": "APPROVE", "head_sha": "abc1234", "on_behalf_of": "lead"})
	if c := last(); c.method != "POST" || c.path != "/api/v1/repos/org/app/upstream/prs/7/review" || c.body["event"] != "APPROVE" || c.body["head_sha"] != "abc1234" || c.body["on_behalf_of"] != "lead" || c.body["body"] != nil {
		t.Errorf("review: %+v", c)
	}
	invoke("combine_upstream_prs_merge", map[string]any{"repo": "org/app", "number": 7, "head_sha": "abc1234", "merge_method": "rebase", "delete_branch": true})
	if c := last(); c.path != "/api/v1/repos/org/app/upstream/prs/7/merge" || c.body["merge_method"] != "rebase" || c.body["delete_branch"] != true || c.body["commit_title"] != nil {
		t.Errorf("merge: %+v", c)
	}
	if res := invoke("combine_upstream_prs_merge", map[string]any{"repo": "org/app", "number": 7, "head_sha": "bad"}); !res.IsError {
		t.Error("409 merge is not a tool error")
	}
	n := len(calls)
	if res := invoke("combine_upstream_prs_merge", map[string]any{"repo": "org/app", "number": 7}); !res.IsError || len(calls) != n {
		t.Error("merge without head_sha reached the API")
	}
	invoke("combine_upstream_prs_close", map[string]any{"repo": "org/app", "number": 7, "comment": "Superseded"})
	if c := last(); c.path != "/api/v1/repos/org/app/upstream/prs/7/close" || c.body["comment"] != "Superseded" {
		t.Errorf("close: %+v", c)
	}
}
