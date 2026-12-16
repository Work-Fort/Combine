package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestReposForgeCLI(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var put map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/repos/org/app/forge/desired":
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &put); err != nil {
				t.Error(err)
			}
			_, _ = w.Write([]byte(`{"repo":"org/app","revision":4,"settings":{},"created_by":"kaz","created_at":"2026-12-16T10:00:00Z"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/forge/desired":
			_, _ = w.Write([]byte(`{"repo":"org/app","revision":4,"settings":{"settings":{"description":"x"},"branch_rules":null},"created_by":"kaz","note":"n","created_at":"2026-12-16T10:00:00Z"}`))
		case r.URL.Path == "/api/v1/repos/org/app/forge/diff":
			_, _ = w.Write([]byte(`{"repo":"org/app","desired_revision":4,"upstream":"github.com/acme/app","drifted":1,"unknown":1,"entries":[
				{"path":"settings.description","status":"differs","desired":"x","live":"y"},
				{"path":"branch_rules[t].bypass_actors","status":"unknown","desired":[]}]}`))
		case r.URL.Path == "/api/v1/repos/org/app/forge/history":
			_, _ = w.Write([]byte(`{"revisions":[{"revision":4,"created_by":"kaz","note":"n","created_at":"2026-12-16T10:00:00Z"}]}`))
		case r.URL.Path == "/api/v1/repos/org/app/forge":
			_, _ = w.Write([]byte(`{"forge":"github","repo":{"host":"github.com","owner":"acme","name":"app"},
				"settings":{"description":"y","unknown":["merge_methods"]},
				"branch_rules":[{"name":"t","targets":["~DEFAULT_BRANCH"],"require_pull_request":true,"unknown":["bypass_actors"]}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	file := filepath.Join(t.TempDir(), "forge.yaml")
	if err := os.WriteFile(file, []byte(`
settings:
  description: x
branch_rules:
  - name: t
    targets: ["~DEFAULT_BRANCH"]
    require_pull_request: true
    bypass_actors:
      - {type: app, id: 123456}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := runCLICmd(t, NewReposCmd(), "", append(args, "--server-url", srv.URL)...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}

	if out := run("forge", "desired", "org/app", "--set-file", file, "--note", "why"); !strings.Contains(out, "stored revision 4") {
		t.Errorf("set output = %q", out)
	}
	if put["note"] != "why" || put["allow_lockout"] != nil {
		t.Errorf("payload = %v", put)
	}
	run("forge", "desired", "org/app", "--set-file", file, "--allow-lockout")
	if put["allow_lockout"] != true {
		t.Errorf("--allow-lockout payload = %v", put)
	}
	// The server decodes the payload into the domain model, numeric ids included.
	data, _ := json.Marshal(put["settings"])
	var settings domain.ForgeDesiredSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.BranchRules) != 1 || (*settings.BranchRules[0].BypassActors)[0].ID != "123456" || *settings.Settings.Description != "x" {
		t.Errorf("settings = %s", data)
	}

	if out := run("forge", "desired", "org/app"); !strings.Contains(out, "revision 4 by kaz") || !strings.Contains(out, "description: x") {
		t.Errorf("desired output = %q", out)
	}
	if out := run("forge", "diff", "org/app"); !strings.Contains(out, "settings.description") || !strings.Contains(out, "unknown: not visible") || !strings.Contains(out, "1 drifted, 1 unknown") {
		t.Errorf("diff output = %q", out)
	}
	if out := run("forge", "history", "org/app"); !strings.Contains(out, "kaz") {
		t.Errorf("history output = %q", out)
	}
	if out := run("forge", "get", "org/app"); !strings.Contains(out, "merge_methods:           (unknown)") && !strings.Contains(out, "(unknown)") {
		t.Errorf("get output = %q", out)
	}
	if _, err := runCLICmd(t, NewReposCmd(), "", "forge", "desired", "org/app", "--note", "x", "--server-url", srv.URL); err == nil {
		t.Error("--note without --set-file accepted")
	}
	if _, err := runCLICmd(t, NewReposCmd(), "", "forge", "desired", "org/app", "--allow-lockout", "--server-url", srv.URL); err == nil {
		t.Error("--allow-lockout without --set-file accepted")
	}
}
