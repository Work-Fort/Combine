package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

type recordedCall struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   map[string]any
}

func runCLICmd(t *testing.T, root *cobra.Command, stdin string, args ...string) (string, error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.ExecuteContext(t.Context())
	return out.String(), err
}

func TestReposAndIssuesAndPRsAndReviewsCLI(t *testing.T) {
	var calls []recordedCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		if len(bytes.TrimSpace(rawBody)) > 0 {
			_ = json.Unmarshal(rawBody, &parsed)
		}
		calls = append(calls, recordedCall{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  r.URL.RawQuery,
			Auth:   r.Header.Get("Authorization"),
			Body:   parsed,
		})

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos":
			_, _ = w.Write([]byte(`[{"name":"org/app","private":true,"hidden":false,"description":"core"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"org/app","private":true}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/org/app":
			_, _ = w.Write([]byte(`{"name":"org/app","private":false,"hidden":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/import":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"repo":{"name":"org/app"},"sync":{"repo":"org/app","branches":[{"ref":"refs/heads/main","action":"created"}]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/upstream/events":
			_, _ = w.Write([]byte(`{"events":[{"seq":42,"type":"ci","action":"completed","result":"failure","branch":"master","occurred_at":"2026-12-15T12:00:00Z"}],"feed_id":"f","next_after":42,"has_more":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/upstream":
			_, _ = w.Write([]byte(`{"repo":"org/app","upstream_url":"https://github.com/org/app.git","public_branches":["main"],"public_tags":["v*"],"sync_mode":"manual","allow_trunk_push":false,"upstream_events":true,"event_sources":[{"source":"issues","status":"forbidden"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/sync":
			_, _ = w.Write([]byte(`{"repo":"org/app","branches":[{"ref":"refs/heads/main","action":"unchanged"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/upstream/publish":
			_, _ = w.Write([]byte(`{"repo":"org/app","branch":"feat/x","upstream_branch":"pr/x","commit":"abc123","upstream_url":"https://github.com/org/app.git","dry_run":false,"pushed":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/upstream/unpublish":
			_, _ = w.Write([]byte(`{"repo":"org/app","upstream_branch":"pr/x","commit":"abc123","upstream_url":"https://github.com/org/app.git","dry_run":false,"deleted":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/issues":
			_, _ = w.Write([]byte(`[{"number":3,"title":"Bug","status":"open","author":{"username":"alice"},"labels":["p1"]}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/issues":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"number":4,"title":"From stdin"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/pulls":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"number":7,"title":"Feat","source_branch":"feat/x","target_branch":"main"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/pulls/7/diff":
			_, _ = w.Write([]byte("diff --git a/a b/a\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/pulls/7/reviews":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":9,"state":"changes_requested"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/pulls/7/merge":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"target branch moved concurrently, retry merge"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	defer srv.Close()

	t.Setenv("COMBINE_SERVER_URL", srv.URL)
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")

	// repos list
	out, err := runCLICmd(t, NewReposCmd(), "", "list")
	if err != nil {
		t.Fatalf("repos list: %v", err)
	}
	if !strings.Contains(out, "org/app") {
		t.Fatalf("repos list output missing org/app:\n%s", out)
	}

	// repos create --json
	out, err = runCLICmd(t, NewReposCmd(), "", "create", "org/app", "--private", "--json")
	if err != nil {
		t.Fatalf("repos create: %v", err)
	}
	if !strings.Contains(out, `"name": "org/app"`) {
		t.Fatalf("expected pretty JSON output, got:\n%s", out)
	}

	// repos update sets changed pointer fields cleanly
	if _, err := runCLICmd(t, NewReposCmd(), "", "update", "org/app", "--hidden"); err != nil {
		t.Fatalf("repos update: %v", err)
	}
	last := calls[len(calls)-1]
	if last.Method != http.MethodPatch || last.Path != "/api/v1/repos/org/app" || last.Body["hidden"] != true {
		t.Fatalf("unexpected repos update call: %+v", last)
	}
	if _, hasPrivate := last.Body["private"]; hasPrivate {
		t.Fatalf("unchanged private flag should not be sent: %+v", last.Body)
	}

	// issues list with filter & create reading --body-file -
	if _, err := runCLICmd(t, NewIssuesCmd(), "", "list", "org/app", "--status", "open"); err != nil {
		t.Fatalf("issues list: %v", err)
	}
	if got := calls[len(calls)-1]; got.Query != "status=open" {
		t.Fatalf("query=%q, want status=open", got.Query)
	}

	if _, err := runCLICmd(t, NewIssuesCmd(), "markdown body\n", "create", "org/app", "--title", "From stdin", "--body-file", "-"); err != nil {
		t.Fatalf("issues create: %v", err)
	}
	if got := calls[len(calls)-1]; got.Body["body"] != "markdown body\n" {
		t.Fatalf("stdin body=%v", got.Body["body"])
	}

	// prs create + diff + reviews submit with inline comment
	if _, err := runCLICmd(t, NewPRsCmd(), "", "create", "org/app", "--title", "Feat", "--source", "feat/x", "--target", "main"); err != nil {
		t.Fatalf("prs create: %v", err)
	}
	if got := calls[len(calls)-1]; got.Body["source_branch"] != "feat/x" || got.Body["target_branch"] != "main" {
		t.Fatalf("unexpected pr create body: %+v", got.Body)
	}

	diffOut, err := runCLICmd(t, NewPRsCmd(), "", "diff", "org/app", "7")
	if err != nil {
		t.Fatalf("prs diff: %v", err)
	}
	if !strings.Contains(diffOut, "diff --git") {
		t.Fatalf("unexpected diff output: %q", diffOut)
	}

	_, err = runCLICmd(t, NewReviewsCmd(), "", "submit", "org/app", "7",
		"--state", "changes_requested",
		"--comment", "main.go:42:left:fix nil check")
	if err != nil {
		t.Fatalf("reviews submit: %v", err)
	}
	revBody := calls[len(calls)-1].Body
	if revBody["state"] != "changes_requested" {
		t.Fatalf("unexpected review state: %+v", revBody)
	}

	// 409 conflict on merge returns non-nil error surfacing server message
	_, err = runCLICmd(t, NewPRsCmd(), "", "merge", "org/app", "7", "--method", "squash")
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected HTTP 409 error on merge conflict, got %v", err)
	}

	// repos import / upstream / sync / publish
	if out, err := runCLICmd(t, NewReposCmd(), "", "import", "org/app", "--upstream", "https://github.com/org/app.git", "--public-branch", "main", "--public-tag", "v*"); err != nil || !strings.Contains(out, "imported org/app") {
		t.Fatalf("repos import: out=%q err=%v", out, err)
	}
	if out, err := runCLICmd(t, NewReposCmd(), "", "events", "org/app", "--after", "41", "--limit", "1"); err != nil ||
		!strings.Contains(out, "ci.completed") || !strings.Contains(out, "--after 42") || calls[len(calls)-1].Query != "after=41&limit=1" {
		t.Fatalf("repos events: out=%q err=%v", out, err)
	}
	if out, err := runCLICmd(t, NewReposCmd(), "", "upstream", "org/app"); err != nil || !strings.Contains(out, "upstream_events:") || !strings.Contains(out, "events[issues]:") {
		t.Fatalf("repos upstream events: out=%q err=%v", out, err)
	}
	if out, err := runCLICmd(t, NewReposCmd(), "", "upstream", "org/app"); err != nil || !strings.Contains(out, "upstream_url:") {
		t.Fatalf("repos upstream: out=%q err=%v", out, err)
	}
	if out, err := runCLICmd(t, NewReposCmd(), "", "sync", "org/app", "--dry-run"); err != nil || !strings.Contains(out, "refs/heads/main") {
		t.Fatalf("repos sync: out=%q err=%v", out, err)
	}
	if out, err := runCLICmd(t, NewReposCmd(), "", "publish", "org/app", "feat/x", "--as", "pr/x"); err != nil || !strings.Contains(out, "published feat/x") {
		t.Fatalf("repos publish: out=%q err=%v", out, err)
	}
	if v, ok := calls[len(calls)-1].Body["force_with_lease"]; ok {
		t.Fatalf("plain publish sent force_with_lease=%v", v)
	}
	sha := strings.Repeat("a", 40)
	for _, lease := range []string{sha, ""} {
		if _, err := runCLICmd(t, NewReposCmd(), "", "publish", "org/app", "feat/x", "--force-with-lease="+lease); err != nil {
			t.Fatalf("repos publish with lease %q: %v", lease, err)
		}
		if v, ok := calls[len(calls)-1].Body["force_with_lease"]; !ok || v != lease {
			t.Fatalf("force_with_lease = %v (sent: %t), want %q", v, ok, lease)
		}
	}
	if _, err := runCLICmd(t, NewReposCmd(), "", "unpublish", "org/app", "pr/x"); err == nil || !strings.Contains(err.Error(), "--expected-sha") {
		t.Fatalf("repos unpublish without --expected-sha: err=%v, want it required", err)
	}
	if out, err := runCLICmd(t, NewReposCmd(), "", "unpublish", "org/app", "pr/x", "--expected-sha="+sha); err != nil || !strings.Contains(out, "deleted pr/x at abc123") {
		t.Fatalf("repos unpublish: out=%q err=%v", out, err)
	}
	if b := calls[len(calls)-1].Body; b["upstream_branch"] != "pr/x" || b["expected_sha"] != sha || b["dry_run"] != false {
		t.Fatalf("repos unpublish body = %v", b)
	}
	if _, err := runCLICmd(t, NewReposCmd(), "", "import", "org/app", "--upstream", "https://github.com/org/app.git", "--allow-trunk-force-push"); err != nil || calls[len(calls)-1].Body["allow_trunk_force_push"] != true {
		t.Fatalf("repos import --allow-trunk-force-push: body=%v err=%v", calls[len(calls)-1].Body, err)
	}
}
