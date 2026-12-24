package mcpbridge

import (
	"io"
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

// The tools hand on the Proto answers as they are.
func TestSettingTools(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var answer []byte
	var call string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		call = r.Method + " " + r.URL.Path + " " + string(body)
		_, _ = w.Write(answer)
	}))
	defer srv.Close()
	c, err := apiclient.New(apiclient.Config{ServerURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := server.NewMCPServer("combine", "test", server.WithToolCapabilities(true))
	registerSettingTools(s, &apiClient{Client: c})

	setting := &combinev1.Setting{Key: "upstream_token_files", Value: proto.String(""), Source: "database", Default: proto.String("")}
	for _, tc := range []struct {
		tool, call string
		args       map[string]any
		answer     proto.Message
	}{
		{"list_settings", "GET /api/v1/settings ", nil, &combinev1.ListSettingsResponse{Settings: []*combinev1.Setting{setting}}},
		{"update_setting", `PUT /api/v1/settings/upstream_token_files {"value":""}`, map[string]any{"key": "upstream_token_files", "value": ""}, setting},
		{"list_setting_changes", "GET /api/v1/settings/changes ", nil, &combinev1.ListSettingChangesResponse{Changes: []*combinev1.SettingChange{{Id: "1"}}}},
	} {
		if answer, err = wire.Marshal(tc.answer); err != nil {
			t.Fatal(err)
		}
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = tc.tool, tc.args
		res, err := s.GetTool(tc.tool).Handler(t.Context(), req)
		if err != nil || res.IsError || len(res.Content) != 1 || call != tc.call {
			t.Errorf("%s: %+v, %v (called %s)", tc.tool, res, err, call)
			continue
		}
		text, _ := res.Content[0].(mcp.TextContent)
		got := tc.answer.ProtoReflect().New().Interface()
		if err := wire.Unmarshal([]byte(text.Text), got); err != nil || !proto.Equal(got, tc.answer) {
			t.Errorf("%s = %s (%v)", tc.tool, text.Text, err)
		}
	}
}
