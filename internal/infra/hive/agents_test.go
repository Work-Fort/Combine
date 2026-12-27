package hive

import (
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestAgent(t *testing.T) {
	answers := map[string]string{
		"/v1/agents/lead-1": `{"id":"lead-1","project":"prj-home","current_project":"prj-1","switch":{"enabled":true}}`,
		"/v1/agents/idle":   `{"id":"idle","project":"prj-home"}`,
		"/v1/agents/off":    `{"id":"off","project":"prj-1","switch":{"enabled":false}}`,
		"/v1/agents/a%2Fb":  `{"id":"a/b"}`,
		"/v1/agents/other":  `{"id":"lead-1"}`,
		"/v1/agents/broken": `{`,
	}
	_, _, cfg := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() == "/v1/agents/hidden" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		body, ok := answers[r.URL.EscapedPath()]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, body)
	})
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]domain.HiveAgent{
		"lead-1": {ID: "lead-1", Enabled: true, ProjectID: "prj-1"},
		"idle":   {ID: "idle", Enabled: true, ProjectID: "prj-home"},
		"off":    {ID: "off", ProjectID: "prj-1"},
		"a/b":    {ID: "a/b", Enabled: true},
	} {
		if got, err := c.Agent(t.Context(), id); err != nil || got != want {
			t.Errorf("agent %s = %+v, %v, want %+v", id, got, err, want)
		}
	}
	for _, id := range []string{"unknown", "", ".", ".."} {
		if _, err := c.Agent(t.Context(), id); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("agent %q = %v, want ErrNotFound", id, err)
		}
	}
	// These say nothing about the agent.
	for _, id := range []string{"hidden", "other", "broken"} {
		if _, err := c.Agent(t.Context(), id); err == nil || errors.Is(err, domain.ErrNotFound) {
			t.Errorf("agent %q = %v, want another error", id, err)
		}
	}
}
