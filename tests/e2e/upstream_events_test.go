// SPDX-License-Identifier: Apache-2.0
package e2e

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// TestUpstreamEvents runs the daemon against a fake GitHub API, from opting in
// to reading the feed.
func TestUpstreamEvents(t *testing.T) {
	t.Parallel()
	const token = "ghp_e2e_events_token"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/repos/acme/app/issues":
			_, _ = w.Write([]byte(`[{"number":5,"title":"Broken","state":"open","user":{"login":"octocat"},"author_association":"NONE",
				"html_url":"https://github.com/acme/app/issues/5","created_at":"2026-12-01T10:00:00Z","updated_at":"2026-12-01T10:00:00Z"}]`))
		case "/repos/acme/app/actions/runs":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	ca, tokenFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=github.com,127.0.0.1",
		"COMBINE_UPSTREAM_ALLOW_PRIVATE=true",
		"COMBINE_UPSTREAM_CA_CERT=" + ca,
		"COMBINE_UPSTREAM_TOKEN_FILE=acme=" + tokenFile,
		"COMBINE_UPSTREAM_GITHUB_API_URL=" + srv.URL,
	})
	cli := exec.Command(combineBin, "admin", "upstream-events", "--poll-interval", "10s")
	cli.Env = append(scrubbedEnviron(), d.DataEnv()...)
	if out, err := cli.CombinedOutput(); err != nil {
		t.Fatalf("upstream-events: %v\n%s", err, out)
	}
	tok := d.SignJWT("user-alice", "alice", "Alice", "user")
	call := func(method, path string, body any) string {
		t.Helper()
		code, raw := doCombineAPI(t, d, tok, method, path, body)
		if code >= 300 {
			t.Fatalf("%s %s = %d: %s", method, path, code, raw)
		}
		return string(raw)
	}
	call(http.MethodPost, "/api/v1/repos", map[string]any{"name": "app"})
	call(http.MethodPatch, "/api/v1/repos/app/upstream", map[string]any{"upstream_url": "https://github.com/acme/app", "upstream_events": true})

	// The first poll starts at a random point of the interval.
	var status string
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		if status = call(http.MethodGet, "/api/v1/repos/app/upstream", nil); strings.Contains(status, `"source":"release_runs"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not polled: %s", status)
		}
	}
	if !strings.Contains(status, `"source":"workflow_runs","status":"forbidden"`) || !strings.Contains(status, `"source":"issues","status":"ok"`) {
		t.Errorf("poll status = %s", status)
	}
	var page struct {
		Events []map[string]any `json:"events"`
		FeedID string           `json:"feed_id"`
	}
	if err := json.Unmarshal([]byte(call(http.MethodGet, "/api/v1/repos/app/upstream/events", nil)), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.FeedID == "" || page.Events[0]["id"] != "github:issue:5:opened" || page.Events[0]["backfill"] != true || len(page.Events[0]) != 22 {
		t.Errorf("feed = %+v", page)
	}
}
