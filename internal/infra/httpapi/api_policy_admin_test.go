package web

import (
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/tests/testports"
)

// kazw holds policy:admin and nothing else, and is no super admin.
func TestPolicyAdminAloneRunsTheServer(t *testing.T) {
	f := fake.New()
	f.Put(domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}, forgetest.FixtureSettings(), forgetest.FixtureRules())
	call := newPolicyAPIWith(t, openTestStore(t), policy.Bootstrap{SuperAdmins: []string{"sub-boss"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir())}, log.Default())
	expect := func(want int, user, method, path, body, contains string) {
		t.Helper()
		if got, resp := call(user, method, path, body); got != want || !strings.Contains(resp, contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, got, want, contains, resp)
		}
	}
	const doc = `{"groups": {"super_admin": ["sub-boss"]}, "combine": [{"repo": "*", "principals": ["kazw"], "capabilities": ["policy:admin"]}]}`
	expect(200, "boss", "PUT", "/policy", doc, "")
	expect(200, "kazw", "GET", "/user", "", `"super_admin":false`)
	expect(403, "bot", "POST", "/repos", `{"name":"org/app"}`, "")

	const desired = `{"settings": {"settings": {"description": "Managed by Combine"}}}`
	for _, c := range []struct {
		want                         int
		method, path, body, contains string
	}{
		{201, "POST", "/repos", `{"name":"org/app"}`, ""},
		{200, "GET", "/repos/org/app", "", ""},
		{200, "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, ""},
		{200, "GET", "/repos/org/app/forge", "", ""},
		{200, "PUT", "/repos/org/app/forge/desired", desired, `"revision":1`},
		{201, "POST", "/repos/org/app/issues", `{"title":"t"}`, ""},
		{200, "GET", "/repos/org/app/webhooks", "", ""},
		{200, "GET", "/settings", "", ""},
		{200, "PUT", "/settings/git_maintenance_workers", `{"value":"4"}`, `"value":"4"`},
		{201, "POST", "/api-keys", `{"name":"n","principal":"worker","scopes":["repo:read"]}`, ""},
		{200, "GET", "/api-keys?principal=worker", "", ""},
		{200, "GET", "/policy/audit", "", ""},
		{200, "POST", "/policy/check", `{"username":"kazw","capability":"repo:forge_admin","repo":"org/app"}`, `"allowed":true`},
		{200, "POST", "/policy/check", `{"username":"kazw","capability":"bundle:act-for-user"}`, `"allowed":false`},
		{200, "POST", "/policy/shared/eval", `{"principal":"kazw","permission":"repo:write","resource":{"repo":"org/app","branch":"main"}}`, `"allowed":true`},
		{201, "POST", "/policy/rules", `{"repo":"*","principals":["pylon"],"capabilities":["bundle:act-for-user"]}`, ""},
	} {
		expect(c.want, "kazw", c.method, c.path, c.body, c.contains)
	}

	// Who is a super admin stays with super admins.
	expect(403, "kazw", "PUT", "/policy/groups/super_admin/members/sub-kazw", "", "")
	expect(403, "kazw", "DELETE", "/policy/groups/super_admin/members/sub-boss", "", "")
	expect(403, "kazw", "PUT", "/policy", strings.Replace(doc, `["sub-boss"]`, `["sub-boss", "sub-kazw"]`, 1), "")
	expect(403, "kazw", "POST", "/policy/rules", `{"repo":"*","principals":["group:super_admin"],"capabilities":["repo:read"]}`, "")
	// A token with the scope repo:read gets no more than that.
	expect(200, "scoped", "GET", "/repos/org/app", "", "")
	expect(403, "scoped", "PATCH", "/repos/org/app/upstream", `{"upstream_url":""}`, "")
	expect(403, "scoped", "GET", "/settings", "", "")
}
