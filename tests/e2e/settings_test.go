package e2e

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// setTokenFiles saves the token files of upstream owners. They must be in the
// daemon's COMBINE_UPSTREAM_TOKEN_DIR.
func setTokenFiles(t *testing.T, admin *harness.APIClient, value string) {
	t.Helper()
	if code := status(t, admin, "PUT", "/api/v1/settings/upstream_token_files", map[string]any{"value": value}); code != http.StatusOK {
		t.Fatalf("set token files = %d", code)
	}
}

// Settings change through the API, CLI and MCP, and the running daemon follows
// without a restart.
func TestSettings(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=root",
		"COMBINE_JOBS_MAINTENANCE=@every 3h",
		"COMBINE_GIT_REF_FORMAT=files",
		"COMBINE_UPSTREAM_TOKEN_DIR=/run/secrets",
	})
	root := d.APIClient(t, "root")

	type setting struct{ Key, Value, Source string }
	get := func(key string) (s setting) {
		t.Helper()
		getJSON(t, root, "/api/v1/settings/"+key, &s)
		return s
	}
	put := func(c *harness.APIClient, key, value string) int {
		t.Helper()
		return status(t, c, "PUT", "/api/v1/settings/"+key, map[string]any{"value": value})
	}
	expectLog := func(want string) {
		t.Helper()
		log, err := os.ReadFile(d.StderrPath())
		if err != nil || !strings.Contains(string(log), want) {
			t.Errorf("daemon log lacks %q (%v):\n%s", want, err, log)
		}
	}

	// Startup values still apply, with a warning.
	expectLog("COMBINE_JOBS_MAINTENANCE is deprecated")
	if s := get("git_maintenance_schedule"); s.Value != "@every 3h" || s.Source != "environment" {
		t.Errorf("environment value = %+v", s)
	}
	if s := get("git_maintenance_workers"); s.Value != "2" || s.Source != "default" {
		t.Errorf("default = %+v", s)
	}
	if code := put(root, "upstream_token_files", "acme=/run/secrets/acme,KazW=/run/secrets/kazw"); code != http.StatusOK {
		t.Errorf("change token files = %d", code)
	}
	if s := get("upstream_token_files"); s.Value != "acme=/run/secrets/acme,kazw=/run/secrets/kazw" || s.Source != "database" {
		t.Errorf("changed token files = %+v", s)
	}
	if code := put(root, "upstream_token_files", "acme=secret"); code != http.StatusBadRequest {
		t.Errorf("relative token file = %d", code)
	}
	if code := put(root, "upstream_token_files", "acme=/etc/hostname"); code != http.StatusBadRequest {
		t.Errorf("token file outside the directory = %d", code)
	}
	// Repositories whose sync mode is auto are synced on a schedule by default.
	if s := get("upstream_sync_schedule"); s.Value != "@every 10m" || s.Source != "default" {
		t.Errorf("upstream sync default = %+v", s)
	}
	refFormat := func(repo string) string {
		t.Helper()
		root.CreateRepo(t, repo, false)
		out, err := exec.Command("git", "-C", filepath.Join(d.DataDir, "repos", repo+".git"), "rev-parse", "--show-ref-format").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if f := refFormat("before"); f != "files" {
		t.Errorf("ref format = %s, want files", f)
	}

	// REST.
	if code := put(d.APIClient(t, "mallory"), "git_ref_format", "reftable"); code != http.StatusForbidden {
		t.Errorf("change without rights = %d", code)
	}
	if code := put(root, "git_ref_format", "reftable"); code != http.StatusOK {
		t.Fatalf("change ref format = %d", code)
	}
	if f := refFormat("after"); f != "reftable" {
		t.Errorf("ref format = %s, want reftable", f)
	}
	if code := put(root, "git_maintenance_schedule", "@every 1s"); code != http.StatusBadRequest {
		t.Errorf("too short schedule = %d", code)
	}

	// CLI. The job is rescheduled by the time the command returns.
	token := d.SignJWT("uuid-root", "root", "root", "user")
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := func(args ...string) (string, error) {
		cmd := exec.Command(combineBin, args...)
		cmd.Env = append(scrubbedEnviron(), d.DataEnv()...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	remote := func(args ...string) (string, error) {
		return cli(append([]string{"settings", "--server-url", "http://" + d.HTTPAddr, "--token-file", tokenFile}, args...)...)
	}
	if out, err := remote("set", "git_maintenance_schedule", "@every 45m"); err != nil || !strings.Contains(out, "database") {
		t.Fatalf("settings set: %v\n%s", err, out)
	}
	expectLog(`job rescheduled job=git-maintenance schedule="@every 45m"`)
	if out, err := remote("set", "git_maintenance_workers", "0"); err == nil || !strings.Contains(out, "from 1 to 64") {
		t.Errorf("accepted zero workers: %s", out)
	}
	if out, err := remote("list"); err != nil || !strings.Contains(out, "@every 45m") || !strings.Contains(out, "hive_sync_interval") {
		t.Errorf("settings list: %v\n%s", err, out)
	}

	// MCP.
	bridge := startMCPBridge(t, fmt.Sprintf("http://%s", d.HTTPAddr), token)
	bridge.call(t, "initialize", map[string]any{
		"protocolVersion": "2024-11-05", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "test-client", "version": "1.0.0"},
	})
	if out := bridge.callTool(t, "update_setting", map[string]any{"key": "upstream_sync_schedule", "value": "@every 20m"}); !strings.Contains(out, `"source":"database"`) {
		t.Errorf("update_setting: %s", out)
	}
	expectLog(`job=upstream-sync schedule="@every 20m"`)
	if out := bridge.callTool(t, "list_settings", nil); !strings.Contains(out, "@every 20m") {
		t.Errorf("list_settings: %s", out)
	}

	// Offline changes are recorded as such. They use the daemon's database.
	if out, err := cli("admin", "upstream-events", "--retention-days", "7"); err != nil {
		t.Fatalf("upstream-events: %v\n%s", err, out)
	}
	if s := get("upstream_events_retention_days"); s.Value != "7" {
		t.Errorf("retention = %+v", s)
	}

	var audit struct {
		Changes []struct {
			Key       string    `json:"key"`
			NewValue  string    `json:"new_value"`
			ActorName string    `json:"actor_name"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"changes"`
	}
	getJSON(t, root, "/api/v1/settings/changes", &audit)
	by := map[string]string{}
	for _, c := range audit.Changes {
		by[c.Key+"="+c.NewValue] = c.ActorName
	}
	for change, actor := range map[string]string{
		"upstream_token_files=acme=/run/secrets/acme,kazw=/run/secrets/kazw": "root",
		"git_ref_format=reftable": "root", "git_maintenance_schedule=@every 45m": "root",
		"upstream_sync_schedule=@every 20m": "root", "upstream_events_retention_days=7": "offline-admin",
	} {
		if by[change] != actor {
			t.Errorf("%s recorded by %q, want %q", change, by[change], actor)
		}
	}
	if out := bridge.callTool(t, "list_setting_changes", nil); !strings.Contains(out, "offline-admin") {
		t.Errorf("list_setting_changes: %s", out)
	}
}
