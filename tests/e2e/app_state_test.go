package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

const appStateSlots = "/combine/v1/app-state/user/slots"

// appStateCheck returns the overall health and the check of the storage folder.
func appStateCheck(t *testing.T, d *harness.Daemon) (code int, severity, message string) {
	t.Helper()
	resp, err := http.Get("http://" + d.HTTPAddr + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Checks []struct{ Name, Severity, Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	for _, c := range body.Checks {
		if c.Name == "app-state" {
			return resp.StatusCode, c.Severity, c.Message
		}
	}
	return resp.StatusCode, "", ""
}

func TestAppStateOffByDefault(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemon(t, combineBin)
	if got := status(t, d.APIClient(t, "ann"), "GET", appStateSlots, nil); got != http.StatusNotFound {
		t.Errorf("GET slots = %d, want 404", got)
	}
	if _, severity, _ := appStateCheck(t, d); severity != "" {
		t.Errorf("health has the check of a module that is off")
	}
}

func TestAppStateSlots(t *testing.T) {
	t.Parallel()
	ca := harness.NewCA(t)
	combineCert, combineKey := ca.Issue(t, "combine")
	mtlsAddr := harness.FreePort()
	volume := filepath.Join(t.TempDir(), "volume")
	if err := os.Mkdir(volume, 0o700); err != nil {
		t.Fatal(err)
	}
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=root",
		"COMBINE_MTLS_ADDR=" + mtlsAddr, "COMBINE_MTLS_CERT=" + combineCert,
		"COMBINE_MTLS_KEY=" + combineKey, "COMBINE_MTLS_CLIENT_CA=" + ca.File,
	})
	folder := filepath.Join(d.DataDir, "app-state")
	if err := os.Symlink(volume, folder); err != nil {
		t.Fatal(err)
	}
	d.Restart(t, "COMBINE_APP_STATE_ENABLED=true")
	if code, severity, msg := appStateCheck(t, d); code != http.StatusOK || severity != "ok" {
		t.Errorf("health = %d %s %s", code, severity, msg)
	}

	ann := d.APIClient(t, "ann")
	resp := ann.DoRequest(t, "GET", appStateSlots, nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "{}" {
		t.Errorf("GET slots = %d %s", resp.StatusCode, body)
	}
	create := map[string]any{"label": "x", "build": map[string]any{
		"project_id": "prj_1", "app_id": "app1", "bundle_digest": strings.Repeat("a", 64),
	}}
	// Nobody owns this project, so nobody may use its apps, admins included.
	for _, user := range []string{"ann", "root"} {
		if got := status(t, d.APIClient(t, user), "POST", appStateSlots, create); got != http.StatusNotFound {
			t.Errorf("%s: create = %d, want 404", user, got)
		}
	}

	// Only the sign-in of a person counts.
	if got := status(t, harness.NewAPIClient(d.HTTPAddr, "bogus"), "GET", appStateSlots, nil); got != http.StatusUnauthorized {
		t.Errorf("bad token = %d, want 401", got)
	}
	agent := harness.NewAPIClient(d.HTTPAddr, d.SignJWT("uuid-bot", "bot", "bot", "agent"))
	if got := status(t, agent, "GET", appStateSlots, nil); got != http.StatusForbidden {
		t.Errorf("agent token = %d, want 403", got)
	}
	cert, key := ca.Issue(t, "pylon")
	if got := status(t, harness.NewMTLSClient(mtlsAddr, ca.TLSConfig(t, cert, key)), "GET", appStateSlots, nil); got != http.StatusForbidden {
		t.Errorf("client certificate = %d, want 403", got)
	}
}

func TestAppStateWithoutFolder(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemon(t, combineBin)
	d.RestartDegraded(t, "COMBINE_APP_STATE_ENABLED=true")
	code, severity, msg := appStateCheck(t, d)
	if code != 218 || severity != "warning" || !strings.Contains(msg, "missing") || strings.Contains(msg, d.DataDir) {
		t.Errorf("health = %d %s %q", code, severity, msg)
	}
	if !strings.Contains(d.Log(t), "the app state folder is missing") {
		t.Error("the log does not say that the folder is missing")
	}
	if _, err := os.Stat(filepath.Join(d.DataDir, "app-state")); err == nil {
		t.Error("the missing folder was created")
	}
}

// The owner of a local server keeps a slot for a build that is stored. Nobody
// else can use the build or see the slot.
func TestAppStateSlotOfStoredBuild(t *testing.T) {
	t.Parallel()
	idp, stopIdP, sign := harness.StartJWKSStub()
	defer stopIdP()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_OIDC_ISSUER=", "COMBINE_OIDC_CLIENT_ID=", // from the seed
		"COMBINE_LOCAL_MODE=true", "COMBINE_SEED_FILE=" + writeLocalSeed(t, "http://"+idp, "http://"+idp+"/jwks", nil),
	})
	// Local mode turns app state on and creates its folder.
	if code, severity, msg := appStateCheck(t, d); code != http.StatusOK || severity != "ok" {
		t.Errorf("health = %d %s %s", code, severity, msg)
	}

	token := sign("uuid-localuser", "localuser", "Local User", "user")
	call := func(want int, token, method, path, contentType string, body []byte) map[string]any {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+d.HTTPAddr+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", contentType)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, raw)
		}
		return out
	}
	send := func(want int, token, method, path string, body any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return call(want, token, method, path, "application/json", raw)
	}

	// Store a build.
	page := []byte("<!doctype html>")
	sum := sha256.Sum256(page)
	sha := hex.EncodeToString(sum[:])
	const uploads = "/api/v1/bundles/uploads"
	id, _ := send(http.StatusOK, token, "POST", uploads, map[string]any{
		"project_id": "prj_1", "app_id": "app1", "job_id": "job_1", "source_sha": strings.Repeat("0", 40),
		"manifest": map[string]any{
			"files":  []any{map[string]any{"path": "index.html", "sha256": sha, "size": len(page), "media_type": "text/html"}},
			"launch": map[string]any{"entry_point": "index.html", "title": "App"},
		},
	})["upload_id"].(string)
	call(http.StatusOK, token, "PUT", uploads+"/"+id+"/files/"+sha, "application/octet-stream", page)
	receipt, _ := send(http.StatusOK, token, "POST", uploads+"/"+id+"/complete", nil)["receipt"].(map[string]any)
	digest, _ := receipt["digest"].(string)

	create := func(app, digest string) map[string]any {
		return map[string]any{"label": "First", "build": map[string]any{"project_id": "prj_1", "app_id": app, "bundle_digest": digest}}
	}
	send(http.StatusNotFound, token, "POST", appStateSlots, create("app1", strings.Repeat("a", 64)))
	send(http.StatusNotFound, token, "POST", appStateSlots, create("app2", digest))
	slot, _ := send(http.StatusOK, token, "POST", appStateSlots, create("app1", digest))["slot"].(map[string]any)
	slotPath := appStateSlots + "/" + slot["id"].(string)

	other := sign("uuid-other", "other", "Other", "user")
	send(http.StatusNotFound, other, "POST", appStateSlots, create("app1", digest))
	send(http.StatusNotFound, other, "PATCH", slotPath, map[string]any{"label": "Mine"})
	send(http.StatusNotFound, other, "DELETE", slotPath, nil)
	if got := send(http.StatusOK, other, "GET", appStateSlots, nil); got["slots"] != nil {
		t.Errorf("someone else sees %v", got)
	}

	send(http.StatusOK, token, "PATCH", slotPath, map[string]any{"label": "Renamed"})
	d.Restart(t)
	slots, _ := send(http.StatusOK, token, "GET", appStateSlots+"?project_id=prj_1&app_id=app1&bundle_digest="+digest, nil)["slots"].([]any)
	if len(slots) != 1 || slots[0].(map[string]any)["label"] != "Renamed" {
		t.Errorf("slots after a restart = %v", slots)
	}

	// The app gateway writes and loads the slot, once a rule lets it act for users.
	const runtime = "/combine/v1/app-state/runtime/"
	grant := map[string]any{
		"user_id": "uuid-localuser", "slot_id": slot["id"], "host": "app.example",
		"build": map[string]any{"project_id": "prj_1", "app_id": "app1", "bundle_digest": digest},
	}
	gateway, _ := send(http.StatusCreated, token, "POST", "/api/v1/api-keys", map[string]any{
		"name": "gateway", "principal": "gateway", "scopes": []string{"bundle:act-for-user"},
	})["key"].(string)
	send(http.StatusForbidden, gateway, "POST", runtime+"load", map[string]any{"grant": grant})
	send(http.StatusCreated, token, "POST", "/api/v1/policy/rules", map[string]any{
		"repo": "*", "principals": []string{"gateway"}, "capabilities": []string{"bundle:act-for-user"},
	})
	send(http.StatusForbidden, token, "POST", runtime+"load", map[string]any{"grant": grant})
	content := []byte(strings.Repeat("state ", 1000))
	sum = sha256.Sum256(content)
	sha = hex.EncodeToString(sum[:])
	write, _ := send(http.StatusOK, gateway, "POST", runtime+"writes", map[string]any{
		"grant": grant, "expected_revision": "0", "idempotency_key": "key-1",
		"files": []any{map[string]any{"path": "a/state.bin", "sha256": sha, "size": len(content)}},
	})["write_id"].(string)
	header, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	raw := func(method, path string, body []byte) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+d.HTTPAddr+runtime+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+gateway)
		req.Header.Set("Combine-App-State-Grant", base64.RawURLEncoding.EncodeToString(header))
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s %s = %d %v (%v)", method, path, resp.StatusCode, resp.Header, err)
		}
		return got
	}
	raw("PUT", "writes/"+write+"/files/"+sha, content)
	send(http.StatusOK, gateway, "POST", runtime+"writes/"+write+"/complete", map[string]any{"grant": grant})
	d.Restart(t)
	snapshot, _ := send(http.StatusOK, gateway, "POST", runtime+"load", map[string]any{"grant": grant})["snapshot"].(map[string]any)
	if snapshot["revision"] != "1" {
		t.Fatalf("snapshot = %v", snapshot)
	}
	if got := raw("GET", "snapshots/"+snapshot["id"].(string)+"/files/"+sha, nil); !bytes.Equal(got, content) {
		t.Errorf("the file has %d bytes, want %d", len(got), len(content))
	}

	// A second device that also started from the empty slot does not get lost.
	stale := map[string]any{"grant": grant, "expected_revision": "0", "idempotency_key": "key-2"}
	write, _ = send(http.StatusOK, gateway, "POST", runtime+"writes", stale)["write_id"].(string)
	conflict, _ := send(http.StatusConflict, gateway, "POST", runtime+"writes/"+write+"/complete", map[string]any{"grant": grant})["conflict"].(map[string]any)
	if conflict["current_revision"] != "1" || conflict["snapshot_id"] == nil {
		t.Errorf("conflict = %v", conflict)
	}
	slots, _ = send(http.StatusOK, token, "GET", appStateSlots+"?conflicts_only=true", nil)["slots"].([]any)
	if len(slots) != 1 || slots[0].(map[string]any)["conflict_count"] != float64(1) {
		t.Errorf("slots with a conflict = %v", slots)
	}

	// The user takes the conflict into a slot of its own. The gateway cannot.
	forkPath := "/combine/v1/app-state/user/snapshots/" + conflict["snapshot_id"].(string) + "/fork"
	fork := map[string]any{"label": "Fork", "destination": grant["build"]}
	send(http.StatusForbidden, gateway, "POST", forkPath, fork)
	forked, _ := send(http.StatusOK, token, "POST", forkPath, fork)["slot"].(map[string]any)
	if from, _ := forked["forked_from"].(map[string]any); from["slot_id"] != slot["id"] || forked["current_revision"] != "1" {
		t.Errorf("fork = %v", forked)
	}
	send(http.StatusOK, token, "DELETE", appStateSlots+"/"+forked["id"].(string), nil)

	// Nobody can be invited who may not use the build.
	const invitations = "/combine/v1/app-state/user/invitations"
	share := map[string]any{"recipient_user_ids": []string{"uuid-other"}}
	send(http.StatusNotFound, token, "POST", "/combine/v1/app-state/user/snapshots/"+snapshot["id"].(string)+"/share", share)
	for query, want := range map[string]int{"?direction=sent": http.StatusOK, "": http.StatusBadRequest} {
		if got := send(want, token, "GET", invitations+query, nil); got["invitations"] != nil {
			t.Errorf("invitations = %v", got)
		}
	}

	// The limits are settings that apply at once.
	send(http.StatusOK, token, "PUT", "/api/v1/settings/web_app_state_budget", map[string]any{"value": "1"})
	full := map[string]any{
		"grant": grant, "expected_revision": "1", "idempotency_key": "key-3",
		"files": []any{map[string]any{"path": "a/state.bin", "sha256": sha, "size": len(content)}},
	}
	if got := send(http.StatusInsufficientStorage, gateway, "POST", runtime+"writes", full); got["code"] != "over_quota" {
		t.Errorf("over the budget = %v", got)
	}

	// The commands need the module for themselves; Combine can go on without it.
	archive := filepath.Join(t.TempDir(), "app-state.tar")
	offline := func(ok bool, args ...string) string {
		t.Helper()
		cmd := exec.Command(combineBin, append([]string{"app-state"}, args...)...)
		cmd.Env = append(scrubbedEnviron(), d.DataEnv()...)
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("app-state %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	if out := offline(false, "export", archive); !strings.Contains(out, "in use") {
		t.Errorf("export while the server runs = %s", out)
	}
	d.Restart(t, "COMBINE_APP_STATE_ENABLED=false")
	if out := offline(true, "export", archive); !strings.Contains(out, "and 1 files") {
		t.Errorf("export = %s", out)
	}
	offline(false, "import", archive)
	if out := offline(true, "cleanup"); !strings.Contains(out, "found 0 files") {
		t.Errorf("cleanup = %s", out)
	}
	d.Restart(t, "COMBINE_APP_STATE_ENABLED=true")

	send(http.StatusOK, token, "DELETE", slotPath, nil)
	send(http.StatusNotFound, gateway, "POST", runtime+"load", map[string]any{"grant": grant})
	if got := send(http.StatusOK, token, "GET", appStateSlots, nil); got["slots"] != nil {
		t.Errorf("slots after delete = %v", got)
	}

	const deleteAll = "/combine/v1/app-state/user/delete-all"
	send(http.StatusOK, token, "POST", appStateSlots, create("app1", digest))
	send(http.StatusForbidden, gateway, "POST", deleteAll, map[string]any{})
	send(http.StatusOK, other, "POST", deleteAll, map[string]any{})
	if got := send(http.StatusOK, token, "GET", appStateSlots, nil); got["slots"] == nil {
		t.Error("someone else deleted the slot")
	}
	send(http.StatusOK, token, "POST", deleteAll, map[string]any{})
	if got := send(http.StatusOK, token, "GET", appStateSlots, nil); got["slots"] != nil {
		t.Errorf("slots after deleting all = %v", got)
	}

	// The export has the slot from before, and it stays deleted.
	d.Restart(t, "COMBINE_APP_STATE_ENABLED=false")
	offline(true, "import", archive)
	d.Restart(t, "COMBINE_APP_STATE_ENABLED=true")
	if got := send(http.StatusOK, token, "GET", appStateSlots, nil); got["slots"] != nil {
		t.Errorf("slots after importing a deleted one = %v", got)
	}
}
