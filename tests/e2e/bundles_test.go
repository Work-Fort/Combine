package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// A build service uploads a web bundle with its client certificate and gets a
// receipt. Another service then makes the build live. A restart changes neither.
func TestWebBundleUpload(t *testing.T) {
	t.Parallel()
	ca := harness.NewCA(t)
	combineCert, combineKey := ca.Issue(t, "combine")
	mtlsAddr := harness.FreePort()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=root",
		"COMBINE_MTLS_ADDR=" + mtlsAddr, "COMBINE_MTLS_CERT=" + combineCert,
		"COMBINE_MTLS_KEY=" + combineKey, "COMBINE_MTLS_CLIENT_CA=" + ca.File,
	})
	root := d.APIClient(t, "root")
	if got := status(t, root, "PUT", "/api/v1/policy", map[string]any{"combine": []any{
		map[string]any{"repo": "bundle:prj_1/*", "principals": []string{"nexus"}, "capabilities": []string{"bundle:upload"}},
		map[string]any{"repo": "bundle:prj_1/*", "principals": []string{"flow"}, "capabilities": []string{"bundle:promote"}},
	}}); got != http.StatusOK {
		t.Fatalf("PUT /policy = %d", got)
	}

	cert, key := ca.Issue(t, "nexus")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: ca.TLSConfig(t, cert, key)}, Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	call := func(want int, method, path string, body []byte) map[string]any {
		t.Helper()
		req, err := http.NewRequest(method, "https://"+mtlsAddr+"/api/v1/bundles/uploads"+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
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

	contents := map[string][]byte{"index.html": []byte("<!doctype html>"), "index.pck": bytes.Repeat([]byte("0123456789abcdef"), 1<<20)} // 16 MiB
	bySHA := map[string][]byte{}
	begin := func(project, job string) []byte {
		var files []map[string]any
		for path, c := range contents {
			sum := sha256.Sum256(c)
			sha := hex.EncodeToString(sum[:])
			bySHA[sha] = c
			files = append(files, map[string]any{"path": path, "sha256": sha, "size": len(c), "media_type": "application/octet-stream"})
		}
		b, err := json.Marshal(map[string]any{
			"project_id": project, "game_id": "app_1", "job_id": job, "source_sha": "0123456789abcdef0123456789abcdef01234567",
			"manifest": map[string]any{"files": files, "launch": map[string]any{"entry_point": "index.html", "title": "Game"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	call(http.StatusForbidden, "POST", "", begin("prj_2", "job_1"))

	up := call(http.StatusOK, "POST", "", begin("prj_1", "job_1"))
	id, _ := up["upload_id"].(string)
	missing, _ := up["missing_sha256"].([]any)
	if id == "" || len(missing) != 2 {
		t.Fatalf("begin = %v", up)
	}
	if e := call(http.StatusConflict, "POST", "/"+id+"/complete", nil); e["code"] != "missing_files" {
		t.Errorf("early complete = %v", e)
	}
	for _, sha := range missing {
		call(http.StatusOK, "PUT", "/"+id+"/files/"+sha.(string), bySHA[sha.(string)])
	}
	receipt, _ := call(http.StatusOK, "POST", "/"+id+"/complete", nil)["receipt"].(map[string]any)
	if receipt["project_id"] != "prj_1" || receipt["job_id"] != "job_1" || receipt["digest"] == nil {
		t.Fatalf("receipt = %v", receipt)
	}
	objects, err := filepath.Glob(filepath.Join(d.DataDir, "bundles", "objects", "prj_1", "*", "*"))
	if err != nil || len(objects) != 2 {
		t.Errorf("objects = %v, %v", objects, err)
	}
	if left, err := os.ReadDir(filepath.Join(d.DataDir, "bundles", "incomplete")); err != nil || len(left) != 0 {
		t.Errorf("incomplete = %v, %v", left, err)
	}

	flow := d.APIClient(t, "flow")
	const live = "/api/v1/bundles/promotions/prj_1/app_1/live"
	if got := status(t, flow, "GET", live, nil); got != http.StatusNotFound {
		t.Errorf("promotion before the first = %d", got)
	}
	promote := map[string]any{"target": map[string]any{
		"project_id": "prj_1", "app_id": "app_1", "channel": "live", "expected_prior_revision": "0",
		"source_sha": receipt["source_sha"], "digest": receipt["digest"],
	}}
	if got := status(t, flow, "POST", "/api/v1/bundles/promotions", promote); got != http.StatusOK {
		t.Fatalf("promote = %d", got)
	}

	d.Restart(t)
	if got := status(t, flow, "GET", live, nil); got != http.StatusOK {
		t.Errorf("promotion after a restart = %d", got)
	}
	if got := status(t, flow, "GET", "/api/v1/bundles/builds/prj_1/app_1", nil); got != http.StatusOK {
		t.Errorf("builds = %d", got)
	}
	client.CloseIdleConnections()
	again, _ := call(http.StatusOK, "POST", "", begin("prj_1", "job_1"))["receipt"].(map[string]any)
	if again["uploaded_at"] != receipt["uploaded_at"] || again["digest"] != receipt["digest"] {
		t.Errorf("receipt after a restart = %v, want %v", again, receipt)
	}
	second := call(http.StatusOK, "POST", "", begin("prj_1", "job_2"))
	if second["missing_sha256"] != nil {
		t.Errorf("the same content is sent again: %v", second)
	}
}
