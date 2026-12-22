package mcpbridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

// list_repo_events hands the feed on unchanged, as plain JSON or ProtoJSON,
// and accepts next_after from either form as the next page's after.
func TestListRepoEventsTool_BothFormats(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	protoJSON := func(p *combinev1.UpstreamEventPage) string {
		t.Helper()
		raw, err := wire.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	var body, uri string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uri = r.URL.RequestURI()
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	registerRepoTools(s, &apiClient{Client: c})
	tool := s.GetTool("list_repo_events")
	if tool == nil {
		t.Fatal("list_repo_events is not registered")
	}
	invoke := func(t *testing.T, args map[string]any) string {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = "list_repo_events", args
		res, err := tool.Handler(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError || len(res.Content) != 1 {
			t.Fatalf("unexpected result: %+v", res)
		}
		text, ok := res.Content[0].(mcp.TextContent)
		if !ok {
			t.Fatalf("unexpected content: %+v", res.Content[0])
		}
		return text.Text
	}

	const feed = "/api/v1/repos/org/app/upstream/events"
	cases := []struct {
		name, body, nextURI string
	}{
		{"plain rows, run_id number", `{"events":[{"seq":42,"type":"workflow_run","action":"completed","run_id":9876543210123}],"feed_id":"f","next_after":42,"oldest_seq":1,"latest_seq":43,"has_more":true}`, feed + "?after=42&limit=100"},
		{"proto rows, run_id string", protoJSON(&combinev1.UpstreamEventPage{
			Events: []*combinev1.UpstreamEvent{{Seq: 42, Type: "workflow_run", Action: "completed", RunId: "9876543210123"}},
			FeedId: "f", NextAfter: 42, OldestSeq: 1, LatestSeq: 43, HasMore: true,
		}), feed + "?after=42&limit=100"},
		{"plain empty page", `{"events":[],"feed_id":"","next_after":0,"oldest_seq":0,"latest_seq":0,"has_more":false}`, feed + "?after=0&limit=100"},
		{"proto empty page", protoJSON(&combinev1.UpstreamEventPage{}), feed + "?after=0&limit=100"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body = tc.body
			got := invoke(t, map[string]any{"repo": "org/app"})
			if got != tc.body {
				t.Errorf("result = %s, want %s", got, tc.body)
			}
			var page map[string]any
			if err := json.Unmarshal([]byte(got), &page); err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"repo": "org/app"}
			if next, ok := page["next_after"]; ok {
				args["after"] = next
			}
			invoke(t, args)
			if uri != tc.nextURI {
				t.Errorf("next page = %s, want %s", uri, tc.nextURI)
			}
		})
	}
}
