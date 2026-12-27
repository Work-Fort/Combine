package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestUpstreamPRsCLI(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	var mu sync.Mutex
	bodies := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPatch {
			var body map[string]any
			data, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(data, &body); err != nil {
				t.Errorf("%s body %q: %v", r.URL.Path, data, err)
			}
			mu.Lock()
			bodies[r.URL.Path] = body
			mu.Unlock()
		}
		pr := `{"number":7,"title":"Bump x","state":"open","author":"dependabot[bot]","source_branch":"dependabot/x","target_branch":"main",
			"head_sha":"0123456789abcdef0123","head_repo":"acme/app","mergeable":true,"mergeable_state":"clean","url":"https://github.com/acme/app/pull/7","body":"Bumps x."}`
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/upstream/prs":
			_, _ = w.Write([]byte(`{"repo":"org/app","upstream":"github.com/acme/app","state":"` + r.URL.Query().Get("state") + `","pull_requests":[` + pr + `,
				{"number":8,"title":"WIP","state":"open","draft":true,"author":"x","source_branch":"main","target_branch":"main","head_sha":"abc"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/upstream/prs/7":
			_, _ = w.Write([]byte(pr))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/repos/org/app/upstream/prs/7":
			_, _ = w.Write([]byte(strings.Replace(pr, `"target_branch":"main"`, `"target_branch":"master"`, 1)))
		case r.URL.Path == "/api/v1/repos/org/app/upstream/prs/7/review":
			_, _ = w.Write([]byte(`{"id":80,"state":"APPROVED","url":"https://github.com/acme/app/pull/7#r80"}`))
		case r.URL.Path == "/api/v1/repos/org/app/upstream/prs/7/merge":
			_, _ = w.Write([]byte(`{"sha":"fedcba9876543210fedc","merged":true,"already_merged":false,"upstream":"github.com/acme/app","merge_method":"rebase",
				"target_branch":"main","base_synced":true,"branch_deleted":false,"branch_delete_warning":"branch not deleted: fork"}`))
		case r.URL.Path == "/api/v1/repos/org/app/upstream/prs/8/merge":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"head_sha_mismatch","error":"pull request head does not match head_sha","head_sha":"abc"}`))
		case r.URL.Path == "/api/v1/repos/org/app/upstream/prs/7/close":
			_, _ = w.Write([]byte(`{"number":7,"state":"closed","url":"https://github.com/acme/app/pull/7"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	run := func(args ...string) (string, error) {
		t.Helper()
		return runCLICmd(t, NewUpstreamCmd(), "", append(args, "--server-url", srv.URL)...)
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}
	body := func(path string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return bodies["/api/v1/repos/org/app/upstream/prs/"+path]
	}

	out := must("prs", "list", "org/app", "--state", "all")
	for _, want := range []string{"#7", "dependabot[bot]", "dependabot/x -> main", "0123456789ab", "Bump x", "#8", "draft"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output lacks %q:\n%s", want, out)
		}
	}
	out = must("prs", "get", "org/app", "7")
	for _, want := range []string{"#7 Bump x", "acme/app:dependabot/x -> main", "Mergeable: true (clean)", "Bumps x."} {
		if !strings.Contains(out, want) {
			t.Errorf("get output lacks %q:\n%s", want, out)
		}
	}
	if _, err := run("prs", "get", "org/app", "x"); err == nil {
		t.Error("get with a bad number succeeded")
	}

	if out := must("prs", "update", "org/app", "7", "--base", "master", "--on-behalf-of", "lead"); !strings.Contains(out, "updated #7 Bump x (dependabot/x -> master)") {
		t.Errorf("update = %q", out)
	}
	b := body("7")
	_, hasTitle := b["title"]
	_, hasBody := b["body"]
	if b["base"] != "master" || b["on_behalf_of"] != "lead" || hasTitle || hasBody {
		t.Errorf("update body = %v", b)
	}
	must("prs", "update", "org/app", "7", "--title", "New", "--body", "")
	b = body("7")
	_, hasBase := b["base"]
	if text, ok := b["body"].(string); b["title"] != "New" || !ok || text != "" || hasBase {
		t.Errorf("update body = %v, want an empty body and no base", b)
	}
	if _, err := run("prs", "update", "org/app", "7"); err == nil || !strings.Contains(err.Error(), "--base, --title or --body") {
		t.Errorf("update of nothing = %v", err)
	}

	if out := must("prs", "review", "org/app", "7", "--event", "approve", "--head-sha", "0123456789abcdef0123", "--on-behalf-of", "lead"); !strings.Contains(out, "APPROVED") {
		t.Errorf("review = %q", out)
	}
	if b := body("7/review"); b["event"] != "APPROVE" || b["head_sha"] != "0123456789abcdef0123" || b["on_behalf_of"] != "lead" || b["body"] != nil {
		t.Errorf("review body = %v", b)
	}
	if _, err := run("prs", "review", "org/app", "7", "--event", "request-changes"); err == nil || !strings.Contains(err.Error(), "--body") {
		t.Errorf("request-changes without body = %v", err)
	}
	if _, err := run("prs", "review", "org/app", "7", "--event", "lgtm"); err == nil {
		t.Error("unknown event succeeded")
	}

	out = must("prs", "merge", "org/app", "7", "--head-sha", "0123456789abcdef0123", "--method", "rebase", "--delete-branch", "--title", "T")
	for _, want := range []string{"#7 merged into main (rebase) as fedcba987654", "synced main", "warning: branch not deleted: fork"} {
		if !strings.Contains(out, want) {
			t.Errorf("merge output lacks %q:\n%s", want, out)
		}
	}
	if b := body("7/merge"); b["head_sha"] != "0123456789abcdef0123" || b["merge_method"] != "rebase" || b["delete_branch"] != true || b["commit_title"] != "T" || b["commit_message"] != nil {
		t.Errorf("merge body = %v", b)
	}
	if _, err := run("prs", "merge", "org/app", "7"); err == nil || !strings.Contains(err.Error(), "--head-sha") {
		t.Errorf("merge without --head-sha = %v", err)
	}
	if _, err := run("prs", "merge", "org/app", "8", "--head-sha", "0123456"); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("merge mismatch = %v", err)
	}

	if out := must("prs", "close", "org/app", "7", "--comment", "Superseded"); !strings.Contains(out, "#7 closed") {
		t.Errorf("close = %q", out)
	}
	if b := body("7/close"); b["comment"] != "Superseded" {
		t.Errorf("close body = %v", b)
	}
}
