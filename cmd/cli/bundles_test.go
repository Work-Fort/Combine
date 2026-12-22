package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Only the command without --dry-run asks the server to remove anything.
func TestBundlesCleanup(t *testing.T) {
	var method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/bundles/cleanup" {
			t.Errorf("path = %s", r.URL.Path)
		}
		method = r.Method
		dryRun := "false"
		if method == http.MethodGet {
			dryRun = "true"
		}
		_, _ = w.Write([]byte(`{"dry_run":` + dryRun + `,"keep_unpromoted":20,"freed_bytes":2048,"removed":[
			{"project_id":"prj_1","app_id":"app_1","digest":"abc","uploaded_at":"2026-12-01T00:00:00Z","freed_bytes":2048}]}`))
	}))
	defer srv.Close()
	t.Setenv("COMBINE_TOKEN", "test")

	for _, c := range []struct {
		args         []string
		method, want string
	}{
		{[]string{"--dry-run"}, http.MethodGet, "Would remove 1 web bundles, freeing 2.0 KiB."},
		{nil, http.MethodPost, "Removed 1 web bundles, freeing 2.0 KiB."},
	} {
		out, err := runCLICmd(t, NewBundlesCmd(), "", append([]string{"cleanup", "--server-url", srv.URL}, c.args...)...)
		if err != nil || method != c.method || !strings.Contains(out, c.want) || !strings.Contains(out, "app_1") {
			t.Errorf("%v: %s, %v: %s", c.args, method, err, out)
		}
	}
}
