package web

import (
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestPolicyRepoName(t *testing.T) {
	for _, tt := range []struct {
		in, want string
		ok       bool
	}{
		{"", "", true},
		{"/", "/", true},
		{"org/app", "org/app", true},
		{"/org/app.git", "org/app", true},
		{"org/../other/x", "other/x", true},
		{"org/.\x1b[0m./other/x", "other/x", true},
		{"org/app.git.git", "org/app.git", false},
	} {
		if got, ok := policyRepoName(tt.in); got != tt.want || ok != tt.ok {
			t.Errorf("policyRepoName(%q) = %q, %v, want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

// A name that the backend cleans to that of another repository must not pass
// with the rights on what it looks like.
func TestCraftedRepoNamesKeepLimits(t *testing.T) {
	st := openTestStore(t)
	call := newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{Ports: testports.Repos(t.TempDir())}, log.Default())
	expect := func(want int, user, method, path, body string) {
		t.Helper()
		if got, resp := call(user, method, path, body); got != want {
			t.Errorf("%s %s %q %s = %d, want %d: %s", user, method, path, body, got, want, resp)
		}
	}
	expect(201, "root", "POST", "/repos", `{"name":"other/x","description":"kept","private":true}`)
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["*"]}
	]}`)

	for _, name := range []string{"org/../other/y", `org/.\u001b[0m./other/y`} {
		expect(403, "bot", "POST", "/repos", `{"name":"`+name+`"}`)
		expect(403, "bot", "POST", "/repos", `{"name":"`+name+`","upstream":"o/r"}`)
		expect(403, "bot", "POST", "/repos/import", `{"name":"`+name+`","upstream_url":"https://github.com/o/r"}`)
	}
	const crafted = "/repos/org/.%1b%5b0m./other/x"
	for _, r := range []struct{ method, path, body string }{
		{"GET", "", ""},
		{"PATCH", "", `{"description":"changed"}`},
		{"DELETE", "", ""},
		{"GET", "/upstream", ""},
		{"PATCH", "/upstream", `{}`},
		{"POST", "/sync", `{}`},
		{"POST", "/upstream/publish", `{"branch":"feat/a"}`},
		{"POST", "/upstream/unpublish", `{"branch":"feat/a"}`},
		{"GET", "/webhooks", ""},
		{"GET", "/pulls", ""},
		{"GET", "/issues", ""},
	} {
		expect(403, "bot", r.method, crafted+r.path, r.body)
	}
	if got, resp := call("root", "GET", "/repos/other/x", ""); got != 200 || !strings.Contains(resp, `"description":"kept"`) {
		t.Errorf("other/x = %d %s, want it unchanged", got, resp)
	}

	// The usual spellings of a name in scope keep working.
	expect(201, "bot", "POST", "/repos", `{"name":"/org/app.git"}`)
	expect(200, "bot", "GET", "/repos/org/app.git", "")
	expect(204, "bot", "DELETE", "/repos/org/app", "")
}
