package mcpbridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Combine/internal/infra/apiclient"
)

func TestWebhookTools_Format(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var sent map[string]any
	var uri string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent, uri = nil, r.Method+" "+r.RequestURI
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&sent)
		}
		_, _ = w.Write([]byte(`[{"id":1,"format":"standard"}]`))
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	registerWebhookTools(s, &apiClient{Client: c})
	invoke := func(name string, args map[string]any) string {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = name, args
		res, err := s.GetTool(name).Handler(t.Context(), req)
		if err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("%s = %+v, %v", name, res, err)
		}
		text, ok := res.Content[0].(mcp.TextContent)
		if !ok {
			t.Fatalf("unexpected content: %+v", res.Content[0])
		}
		return text.Text
	}

	args := map[string]any{"repo": "r", "url": "https://example.com"}
	invoke("create_webhook", args)
	if _, ok := sent["format"]; ok {
		t.Errorf("sent a format nobody gave: %v", sent)
	}
	args["format"] = "standard"
	invoke("create_webhook", args)
	if sent["format"] != "standard" {
		t.Errorf("sent = %v, want format standard", sent)
	}
	if out := invoke("list_webhooks", map[string]any{"repo": "r"}); !strings.Contains(out, "standard") {
		t.Errorf("list_webhooks = %s, want the format", out)
	}

	invoke("redeliver_webhook_delivery", map[string]any{"repo": "org/r", "id": 3, "delivery_id": "abc"})
	if want := "POST /api/v1/repos/org/r/webhooks/3/deliveries/abc/redeliver"; uri != want {
		t.Errorf("request = %s, want %s", uri, want)
	}
	invoke("redeliver_failed_webhook_deliveries", map[string]any{"repo": "org/r", "id": 3, "since": "2026-12-23T15:54:00+01:00"})
	if want := "POST /api/v1/repos/org/r/webhooks/3/deliveries/redeliver?failed=true&since=2026-12-23T15%3A54%3A00%2B01%3A00"; uri != want {
		t.Errorf("request = %s, want %s", uri, want)
	}
}
