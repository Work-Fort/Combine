package mcpbridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

func TestDispatchCIWorkflowTool(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var requested string
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested, sent = r.Method+" "+r.URL.Path, nil
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"run_id":77}`))
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	registerCITools(s, &apiClient{Client: c})
	invoke := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = "dispatch_ci_workflow", args
		res, err := s.GetTool(req.Params.Name).Handler(t.Context(), req)
		if err != nil || len(res.Content) != 1 {
			t.Fatalf("%v = %+v, %v", args, res, err)
		}
		return res
	}

	inputs := map[string]any{"arch": "arm64", "fast": true}
	res := invoke(map[string]any{"repo": "org/app", "workflow": "check.yml", "ref": "topic", "inputs": inputs})
	if text, ok := res.Content[0].(mcp.TextContent); !ok || res.IsError || !strings.Contains(text.Text, "77") {
		t.Errorf("result = %+v", res)
	}
	if requested != "POST /api/v1/repos/org/app/ci/workflows/check.yml/dispatch" ||
		!reflect.DeepEqual(sent, map[string]any{"ref": "topic", "inputs": inputs}) {
		t.Errorf("sent %s %v", requested, sent)
	}
	requested = ""
	for _, args := range []map[string]any{{"repo": "org/app"}, {"repo": "org/app", "workflow": "a/b.yml"}} {
		if res := invoke(args); !res.IsError || requested != "" {
			t.Errorf("%v = %+v, requested %q", args, res, requested)
		}
	}
}

func TestCancelCIRunTool(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var requested string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = r.Method + " " + r.URL.RequestURI()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"run_id":901}`))
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	registerCITools(s, &apiClient{Client: c})
	const path = "POST /api/v1/repos/org/app/ci/runs/901/cancel"
	for _, tc := range []struct {
		args map[string]any
		want string // empty when the call is refused
	}{
		{map[string]any{"repo": "org/app", "run": float64(901)}, path},
		{map[string]any{"repo": "org/app", "run": float64(901), "force": true}, path + "?force=true"},
		{map[string]any{"repo": "org/app"}, ""},
		{map[string]any{"run": float64(901)}, ""},
	} {
		requested = ""
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = "cancel_ci_run", tc.args
		res, err := s.GetTool(req.Params.Name).Handler(t.Context(), req)
		if err != nil || res.IsError != (tc.want == "") || requested != tc.want {
			t.Errorf("%v = %+v, %v; requested %q, want %q", tc.args, res, err, requested, tc.want)
		}
	}
}
