package e2e

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// TestForgeUnavailable covers a GitHub outage: the API says that GitHub
// failed, reads are retried once and merges never.
func TestForgeUnavailable(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	var (
		mu       sync.Mutex
		down     = map[string]bool{}
		requests = map[string]int{}
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		mu.Lock()
		requests[key]++
		fail := down[key]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case fail:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"unicorn body"}`))
		case key == "GET /repos/acme/app/pulls/7":
			_, _ = w.Write([]byte(`{"number":7,"title":"x","state":"open","head":{"ref":"x","sha":"` + sha + `","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	ca, tokenFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte("ghp_e2e_token"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=kazw",
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=github.com,127.0.0.1",
		"COMBINE_UPSTREAM_ALLOW_PRIVATE=true",
		"COMBINE_UPSTREAM_CA_CERT=" + ca,
		"COMBINE_UPSTREAM_TOKEN_DIR=" + dir,
		"COMBINE_UPSTREAM_GITHUB_API_URL=" + srv.URL,
	})
	admin := d.APIClient(t, "kazw")
	setTokenFiles(t, admin, "acme="+tokenFile)
	call := func(method, path string, body any) (int, string) {
		t.Helper()
		resp := admin.DoRequest(t, method, path, body)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}
	admin.CreateRepo(t, "app", false)
	if code, body := call("PATCH", "/api/v1/repos/app/upstream", map[string]any{"upstream_url": "https://github.com/acme/app"}); code != http.StatusOK {
		t.Fatalf("upstream: %d %s", code, body)
	}

	for _, tc := range []struct {
		name, method, path string
		body               any
		upstream           string
		requests           int
	}{
		{"merge", "POST", "/api/v1/repos/app/upstream/prs/7/merge", map[string]any{"head_sha": sha}, "PUT /repos/acme/app/pulls/7/merge", 1},
		{"checks", "GET", "/api/v1/repos/app/ci/checks?sha=" + sha, nil, "GET /repos/acme/app/commits/" + sha + "/check-runs", 2},
		{"pull request", "GET", "/api/v1/repos/app/upstream/prs/7", nil, "GET /repos/acme/app/pulls/7", 2},
	} {
		mu.Lock()
		down[tc.upstream] = true
		requests[tc.upstream] = 0
		mu.Unlock()
		code, body := call(tc.method, tc.path, tc.body)
		if code != http.StatusBadGateway || !strings.Contains(body, "GitHub answered 503 Service Unavailable; try again shortly") || strings.Contains(body, "unicorn") {
			t.Errorf("%s = %d %s", tc.name, code, body)
		}
		mu.Lock()
		if n := requests[tc.upstream]; n != tc.requests {
			t.Errorf("%s: %d upstream requests, want %d", tc.name, n, tc.requests)
		}
		mu.Unlock()
	}
}
