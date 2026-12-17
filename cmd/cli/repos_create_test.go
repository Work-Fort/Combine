package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestReposCreateUpstreamCLI(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/repos" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		w.WriteHeader(http.StatusCreated)
		if body["upstream"] == nil {
			_, _ = w.Write([]byte(`{"name":"org/local","private":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"repo":{"name":"org/new","private":true},"sync":{"repo":"org/new","upstream_url":"https://github.com/acme/new.git"}}`))
	}))
	defer srv.Close()
	t.Setenv("COMBINE_SERVER_URL", srv.URL)
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")

	out, err := runCLICmd(t, NewReposCmd(), "", "create", "org/new", "--upstream", "acme/new", "--private",
		"--description", "New", "--project", "Proj", "--public-branch", "master", "--public-tag", "v*",
		"--sync-mode", "auto", "--allow-trunk-push", "--upstream-events", "--release-workflow", "Ship")
	if err != nil {
		t.Fatalf("repos create --upstream: %v", err)
	}
	if !strings.Contains(out, "created org/new (private=true) tracking new GitHub repository acme/new (https://github.com/acme/new.git)") {
		t.Errorf("output = %q", out)
	}
	want := map[string]any{
		"name": "org/new", "upstream": "acme/new", "private": true, "description": "New", "project_name": "Proj",
		"public_branches": []any{"master"}, "public_tags": []any{"v*"}, "sync_mode": "auto",
		"allow_trunk_push": true, "upstream_events": true, "release_workflow": "Ship",
	}
	if !reflect.DeepEqual(bodies[0], want) {
		t.Errorf("request = %v\nwant %v", bodies[0], want)
	}

	// Without --upstream the output and request are unchanged.
	out, err = runCLICmd(t, NewReposCmd(), "", "create", "org/local")
	if err != nil {
		t.Fatal(err)
	}
	if out != "created org/local (private=false)\n" {
		t.Errorf("output = %q", out)
	}
	if !reflect.DeepEqual(bodies[1], map[string]any{"name": "org/local"}) {
		t.Errorf("request = %v", bodies[1])
	}

	// Tracking flags need --upstream; nothing is sent.
	if _, err := runCLICmd(t, NewReposCmd(), "", "create", "org/x", "--sync-mode", "auto"); err == nil || !strings.Contains(err.Error(), "--sync-mode needs --upstream") {
		t.Errorf("err = %v", err)
	}
	if len(bodies) != 2 {
		t.Errorf("requests = %d, want 2", len(bodies))
	}
}
