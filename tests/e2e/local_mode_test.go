package e2e

import (
	"context"
	"encoding/json"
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

const seededFlowKey = "cbk_e2eFlowKey-0123456789_abcdefghijklmnopqrstuvw"

func writeLocalSeed(t *testing.T, issuer, jwksURL string, change func(map[string]any)) string {
	t.Helper()
	doc := map[string]any{
		"schema": "workfort.local-seed/v1", "service": "combine",
		"oidc":          map[string]any{"issuer": issuer, "jwks_url": jwksURL, "audience": "combine"},
		"human":         map[string]any{"sub": "uuid-localuser", "username": "localuser", "role": "super_admin"},
		"identities":    []any{map[string]any{"username": "flow", "type": "service", "role": "admin", "keys": []string{seededFlowKey}}},
		"worker_policy": map[string]any{"principal_prefix": "local-worker-", "role": "local-worker"},
	}
	if change != nil {
		change(doc)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, data, 0o400); err != nil {
		t.Fatal(err)
	}
	return path
}

// A first start from a seed, then life without the seed file.
func TestLocalMode(t *testing.T) {
	t.Parallel()
	idp, stopIdP, sign := harness.StartJWKSStub()
	defer stopIdP()
	seedFile := writeLocalSeed(t, "http://"+idp, "http://"+idp+"/jwks", nil)
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_OIDC_ISSUER=", "COMBINE_OIDC_CLIENT_ID=", // only the seed says
		"COMBINE_LOCAL_MODE=true", "COMBINE_SEED_FILE=" + seedFile, "COMBINE_DEBUG=true",
	})
	logHas := func(want string) bool {
		t.Helper()
		data, err := os.ReadFile(d.StderrPath())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(data), want)
	}
	if !logHas("seed imported") {
		t.Error("the import is not logged")
	}
	d.Restart(t)
	if !logHas("seed ignored: already initialized") {
		t.Error("the ignored seed is not logged")
	}
	if err := os.Remove(seedFile); err != nil {
		t.Fatal(err)
	}
	d.Restart(t)

	person := harness.NewAPIClient(d.HTTPAddr, sign("uuid-localuser", "localuser", "Local User", "user"))
	expect := func(want int, who string, c *harness.APIClient, method, path string, body any) {
		t.Helper()
		if got := status(t, c, method, "/api/v1"+path, body); got != want {
			t.Errorf("%s: %s %s = %d, want %d", who, method, path, got, want)
		}
	}
	isSuperAdmin := func(c *harness.APIClient) bool {
		t.Helper()
		var user struct {
			SuperAdmin bool `json:"super_admin"`
		}
		getJSON(t, c, "/api/v1/user", &user)
		return user.SuperAdmin
	}

	// The person is a super admin, but their key is not.
	if !isSuperAdmin(person) {
		t.Error("the person is not a super admin")
	}
	expect(200, "person", person, "GET", "/policy", nil)
	person.CreateRepo(t, "app", true)
	resp := person.DoRequest(t, "POST", "/api/v1/user/tokens", map[string]any{"name": "laptop"})
	var token struct {
		Token string `json:"token"`
	}
	err := json.NewDecoder(resp.Body).Decode(&token)
	resp.Body.Close()
	if err != nil || token.Token == "" {
		t.Fatalf("create token = %d, %v", resp.StatusCode, err)
	}
	personKey := harness.NewAPIClient(d.HTTPAddr, token.Token)
	if isSuperAdmin(personKey) {
		t.Error("the person's key is a super admin")
	}
	expect(200, "person's key", personKey, "GET", "/repos/app", nil)
	expect(403, "person's key", personKey, "GET", "/policy", nil)
	expect(403, "person's key", personKey, "GET", "/api-keys?principal=flow", nil)
	stranger := harness.NewAPIClient(d.HTTPAddr, sign("uuid-other", "other", "Other", "user"))
	expect(403, "stranger", stranger, "GET", "/repos/app", nil)

	// Flow manages workers' keys, pull requests and issues, and reads
	// repositories, but cannot write to them.
	flow := harness.NewAPIClient(d.HTTPAddr, seededFlowKey)
	expect(403, "flow", flow, "GET", "/policy", nil)
	expect(403, "flow", flow, "PUT", "/policy", map[string]any{})
	expect(403, "flow", flow, "POST", "/policy/rules", map[string]any{"repo": "*", "principals": []string{"flow"}, "capabilities": []string{"*"}})
	expect(200, "flow", flow, "GET", "/repos/app", nil)
	var repos []struct{ Name string }
	getJSON(t, flow, "/api/v1/repos", &repos)
	if len(repos) != 1 || repos[0].Name != "app" {
		t.Errorf("flow lists repositories %v, want app", repos)
	}
	expect(403, "flow", flow, "POST", "/repos", map[string]any{"name": "flow-repo"})
	expect(403, "flow", flow, "PATCH", "/repos/app", map[string]any{"private": false})
	resp = flow.DoRequest(t, "POST", "/api/v1/api-keys", map[string]any{
		"name": "wi-1", "principal": "local-worker-wi-1",
		"scopes": []string{"repo:read", "repo:write", "pr:read", "pr:write", "issue:read", "issue:write"},
	})
	var worker struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	err = json.NewDecoder(resp.Body).Decode(&worker)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusCreated || worker.Key == "" {
		t.Fatalf("create worker key = %d, %v", resp.StatusCode, err)
	}

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	push := func(key, branch string) bool {
		t.Helper()
		return tryGit(t, dir, nil, "-c", "http.extraHeader=Authorization: Bearer "+key,
			"push", fmt.Sprintf("http://%s/app.git", d.HTTPAddr), "HEAD:refs/heads/"+branch)
	}
	if !push(worker.Key, "feat/wi-1") {
		t.Error("the worker cannot push")
	}
	if !push(token.Token, "main") {
		t.Error("the person's key cannot push")
	}
	lsRemote := func(key string) bool {
		t.Helper()
		return tryGit(t, dir, nil, "-c", "http.extraHeader=Authorization: Bearer "+key,
			"ls-remote", "--exit-code", fmt.Sprintf("http://%s/app.git", d.HTTPAddr), "refs/heads/feat/wi-1")
	}
	if !lsRemote(seededFlowKey) {
		t.Error("flow cannot see the worker's branch")
	}
	if lsRemote("cbk_unknown") {
		t.Error("an unknown key sees the worker's branch")
	}
	if push(seededFlowKey, "feat/flow") {
		t.Error("flow pushed")
	}
	pr := flow.CreatePullRequest(t, "app", "Title", "", "feat/wi-1", "main")
	prPath := fmt.Sprintf("/repos/app/pulls/%v", pr["number"])
	expect(200, "flow", flow, "PATCH", prPath, map[string]any{"title": "New title"})
	var updated struct{ Title, Status string }
	getJSON(t, flow, "/api/v1"+prPath, &updated)
	if updated.Title != "New title" {
		t.Errorf("pull request title = %q", updated.Title)
	}
	expect(403, "flow", flow, "POST", prPath+"/merge", map[string]any{"merge_method": "merge"})
	issuePath := fmt.Sprintf("/repos/app/issues/%v", person.CreateIssue(t, "app", "Bug", "")["number"])
	expect(200, "flow", flow, "PATCH", issuePath, map[string]any{"status": "closed"})
	getJSON(t, flow, "/api/v1"+issuePath, &updated)
	if updated.Status != "closed" {
		t.Errorf("issue status = %q", updated.Status)
	}
	expect(204, "flow", flow, "DELETE", "/api-keys/"+worker.ID, nil)
	if push(worker.Key, "feat/wi-1-again") {
		t.Error("the revoked key still works")
	}

	// The saved sign-in values are not settings.
	expect(404, "person", person, "GET", "/settings/local_oidc_issuer", nil)
	expect(404, "person", person, "PUT", "/settings/local_oidc_issuer", map[string]any{"value": "http://evil"})
	var listed struct{ Settings []struct{ Key string } }
	getJSON(t, person, "/api/v1/settings", &listed)
	if len(listed.Settings) == 0 {
		t.Error("no settings are listed")
	}
	for _, s := range listed.Settings {
		if strings.HasPrefix(s.Key, "local_oidc") {
			t.Errorf("%s is listed", s.Key)
		}
	}

	// Explicit values win over the saved ones, which only local mode uses.
	d.Restart(t, "COMBINE_OIDC_AUDIENCES=elsewhere")
	expect(401, "person with the seeded audience", person, "GET", "/user", nil)
	d.Restart(t, "COMBINE_OIDC_AUDIENCES=elsewhere,combine")
	expect(200, "person", person, "GET", "/user", nil)
	d.Restart(t, "COMBINE_OIDC_AUDIENCES=", "COMBINE_LOCAL_MODE=false", "COMBINE_SEED_FILE=")
	expect(401, "person outside local mode", person, "GET", "/user", nil)
	expect(403, "flow outside local mode", flow, "GET", "/policy", nil)

	for _, secret := range []string{seededFlowKey, worker.Key, token.Token} {
		if logHas(secret) {
			t.Error("the daemon logged a plaintext key")
		}
	}
}

const seededGatewayKey = "cbk_e2eGatewayKey-0123456789_abcdefghijklmnopqrst"

// An install without an app gateway gets one from an update, once.
func TestLocalModeUpdate(t *testing.T) {
	t.Parallel()
	idp, stopIdP, sign := harness.StartJWKSStub()
	defer stopIdP()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_OIDC_ISSUER=", "COMBINE_OIDC_CLIENT_ID=", // only the seed says
		"COMBINE_LOCAL_MODE=true", "COMBINE_SEED_FILE=" + writeLocalSeed(t, "http://"+idp, "http://"+idp+"/jwks", nil),
	})
	update := func(generatedAt string) string {
		return "COMBINE_SEED_FILE=" + writeLocalSeed(t, "", "", func(doc map[string]any) {
			clear(doc)
			doc["schema"], doc["service"], doc["update"], doc["generated_at"] = "workfort.local-seed/v1", "combine", true, generatedAt
			doc["identities"] = []any{map[string]any{"username": "gateway", "type": "service", "role": "app-gateway", "keys": []string{seededGatewayKey}}}
		})
	}
	person := harness.NewAPIClient(d.HTTPAddr, sign("uuid-localuser", "localuser", "Local User", "user"))
	gateway := harness.NewAPIClient(d.HTTPAddr, seededGatewayKey)
	// Loading for a user needs the right to act for them: 403 without it, 401
	// without a valid key. The empty request itself is invalid.
	load := func(step string, allowed bool) {
		t.Helper()
		got := status(t, gateway, "POST", "/combine/v1/app-state/runtime/load", map[string]any{})
		if refused := got == http.StatusUnauthorized || got == http.StatusForbidden; refused == allowed {
			t.Errorf("%s: load = %d", step, got)
		}
	}
	load("before", false)
	d.Restart(t, update("2026-12-22T00:00:00Z"))
	load("updated", true)
	for path, want := range map[string]int{"/repos": 200, "/policy": 403, "/api-keys?principal=flow": 403} {
		if got := status(t, gateway, "GET", "/api/v1"+path, nil); got != want {
			t.Errorf("gateway: GET %s = %d, want %d", path, got, want)
		}
	}
	if got := status(t, gateway, "POST", "/api/v1/repos", map[string]any{"name": "x"}); got != 403 {
		t.Errorf("gateway: create repository = %d, want 403", got)
	}
	d.Restart(t)
	load("restarted", true)

	var keys []struct{ ID string }
	getJSON(t, person, "/api/v1/api-keys?principal=gateway", &keys)
	if len(keys) != 1 {
		t.Fatalf("keys = %v, want 1", keys)
	}
	if got := status(t, person, "DELETE", "/api/v1/api-keys/"+keys[0].ID, nil); got != 204 {
		t.Fatalf("revoke = %d", got)
	}
	d.Restart(t, update("2026-12-23T00:00:00Z"))
	load("removed", false)

	var budget struct{ Value, Source string }
	getJSON(t, person, "/api/v1/settings/web_bundle_budget", &budget)
	if budget.Value != "20GiB" || budget.Source != "default" {
		t.Errorf("budget = %+v", budget)
	}
	if strings.Contains(d.Log(t), seededGatewayKey) {
		t.Error("the daemon logged the key")
	}
}

func TestLocalModeRefusesToStart(t *testing.T) {
	t.Parallel()
	good := writeLocalSeed(t, "http://127.0.0.1:1", "http://127.0.0.1:1/jwks", nil)
	badRole := writeLocalSeed(t, "http://127.0.0.1:1", "http://127.0.0.1:1/jwks", func(d map[string]any) {
		d["identities"].([]any)[0].(map[string]any)["role"] = "super_admin"
	})
	readable := writeLocalSeed(t, "http://127.0.0.1:1", "http://127.0.0.1:1/jwks", nil)
	if err := os.Chmod(readable, 0o444); err != nil {
		t.Fatal(err)
	}
	update := writeLocalSeed(t, "http://127.0.0.1:1", "http://127.0.0.1:1/jwks", func(d map[string]any) { d["update"] = true })
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"seed without local mode", "--seed-file requires --local-mode", []string{"--seed-file", good}},
		{"policy file", "cannot be combined with --policy-file", []string{"--local-mode", "--seed-file", good, "--policy-file", "x"}},
		{"bootstrap admin", "cannot be combined with --bootstrap-admin", []string{"--local-mode", "--seed-file", good, "--bootstrap-admin", "x"}},
		{"bootstrap super admin", "cannot be combined with --bootstrap-super-admin", []string{"--local-mode", "--seed-file", good, "--bootstrap-super-admin", "x"}},
		{"no seed", "there is no seed file", []string{"--local-mode", "--seed-file", good + ".gone"}},
		{"invalid seed", "identities[0].role", []string{"--local-mode", "--seed-file", badRole}},
		{"update of a new server", "is an update, but this server is not set up yet", []string{"--local-mode", "--seed-file", update}},
		{"readable seed", "must have no access", []string{"--local-mode", "--seed-file", readable}},
		{"key URL without issuer", "--oidc-jwks-url requires --oidc-issuer", []string{"--oidc-jwks-url", "http://127.0.0.1:1/jwks"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, combineBin, append([]string{"daemon"}, tc.args...)...)
			cmd.Env = append(scrubbedEnviron(),
				"COMBINE_DATA_PATH="+dir,
				"COMBINE_DB_DATA_SOURCE="+filepath.Join(dir, "combine.db"),
				"COMBINE_SSH_LISTEN_ADDR="+harness.FreePort(),
				"COMBINE_HTTP_LISTEN_ADDR="+harness.FreePort(),
				"COMBINE_STATS_ENABLED=false",
			)
			out, err := cmd.CombinedOutput()
			if err == nil || ctx.Err() != nil || !strings.Contains(string(out), tc.want) {
				t.Errorf("daemon = %v, want %q:\n%s", err, tc.want, out)
			}
			if strings.Contains(string(out), seededFlowKey) {
				t.Error("the output has the key")
			}
		})
	}
}
