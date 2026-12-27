package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testports"
)

// newPolicyAPI returns a function that calls a router as the named user.
func newPolicyAPI(t *testing.T, bootstrap []string) func(user, method, path, body string) (int, string) {
	t.Helper()
	return newPolicyAPIOn(t, openTestStore(t), policy.Bootstrap{Admins: bootstrap}, log.Default())
}

// newPolicyAPIOn is newPolicyAPI on the given store. A cbk_ key also works as
// the user.
func newPolicyAPIOn(t *testing.T, st domain.Store, bootstrap policy.Bootstrap, logger *log.Logger) func(user, method, path, body string) (int, string) {
	t.Helper()
	return newPolicyAPIWith(t, st, bootstrap, backend.BackendConfig{}, logger)
}

// newPolicyAPIWith is newPolicyAPIOn with a backend configuration, whose
// directories it fills in.
func newPolicyAPIWith(t *testing.T, st domain.Store, bootstrap policy.Bootstrap, beCfg backend.BackendConfig, logger *log.Logger) func(user, method, path, body string) (int, string) {
	t.Helper()
	router := newPolicyRouter(t, st, bootstrap, beCfg, logger)
	return func(user, method, path, body string) (int, string) {
		req := httptest.NewRequestWithContext(context.Background(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
}

// newPolicyRouter returns the API router of newPolicyAPIWith, for tests that
// need to set headers or read response headers.
func newPolicyRouter(t *testing.T, st domain.Store, bootstrap policy.Bootstrap, beCfg backend.BackendConfig, logger *log.Logger) http.Handler {
	t.Helper()
	return newPolicyRouterWithConfig(t, config.DefaultConfig(), st, bootstrap, beCfg, logger)
}

// newPolicyRouterWithConfig is newPolicyRouter with a server configuration,
// whose data path it fills in.
func newPolicyRouterWithConfig(t *testing.T, cfg *config.Config, st domain.Store, bootstrap policy.Bootstrap, beCfg backend.BackendConfig, logger *log.Logger) http.Handler {
	t.Helper()
	ctx, ha := newPolicyContext(t, cfg, st, bootstrap, beCfg, logger)
	return NewRouter(ctx, ha)
}

// newPolicyContext returns what NewRouter needs for newPolicyRouterWithConfig.
func newPolicyContext(t *testing.T, cfg *config.Config, st domain.Store, bootstrap policy.Bootstrap, beCfg backend.BackendConfig, logger *log.Logger) (context.Context, *HTTPAuth) {
	t.Helper()
	cfg.DataPath = t.TempDir()

	users := map[string]domain.Caller{}
	for _, u := range []string{"root", "kazw", "ops", "bot", "adm", "boss"} {
		users[u] = domain.Caller{Subject: "sub-" + u, Username: u, Name: u, AuthMethod: "oidc"}
	}
	// People signed in as themselves.
	for _, u := range []string{"adm", "boss"} {
		id := users[u]
		id.Type = domain.IdentityTypeUser
		users[u] = id
	}
	for _, u := range []string{"person-1", "person-2"} {
		users[u] = domain.Caller{
			Subject: u, Username: u, Name: u, AuthMethod: "oidc", Type: domain.IdentityTypeUser, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: u},
		}
	}
	// An agent with a certificate, which can be in a team.
	users["robot"] = domain.Caller{
		Subject: "robot", Username: "robot", Name: "robot", AuthMethod: "mtls", Type: domain.IdentityTypeAgent,
		Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "robot"},
	}
	// Services with certificates.
	for _, u := range []string{"service-flow", "service-other"} {
		users[u] = domain.Caller{
			Subject: u, Username: u, Name: u, AuthMethod: "mtls", Type: domain.IdentityTypeAgent,
			Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: u},
		}
	}
	// People of Hive's teams.
	for _, u := range []string{"person-1", "person-2"} {
		users[u] = domain.Caller{
			Subject: u, Username: u, Name: u, AuthMethod: "oidc", Type: domain.IdentityTypeUser,
			Principal: domain.Principal{Kind: domain.PrincipalUser, ID: u},
		}
	}
	users["scoped"] = domain.Caller{Subject: "sub-kazw", Username: "kazw", Name: "kazw", AuthMethod: "oidc", Scopes: []string{"repo:read"}}
	ha := NewHTTPAuth(HTTPAuthOptions{OIDCValidator: &mapTokenValidator{tokens: users}, Store: st})

	ctx := config.WithContext(context.Background(), cfg)
	if beCfg.Ports.Repos == nil {
		beCfg.Ports = testports.Repos(t.TempDir())
	}
	beCfg.Ports.Webhooks = testports.Webhooks(cfg)
	beCfg.Ports = testports.Fill(beCfg.Ports, cfg.DataPath)
	ctx = backend.WithContext(ctx, backend.New(ctx, st, beCfg, logger))
	ctx = domain.WithStoreContext(ctx, st)
	ctx = log.WithContext(ctx, logger)
	provider := policy.NewProvider(st, nil, bootstrap)
	ctx = policy.WithProviderContext(ctx, provider)
	return appaccess.WithContext(ctx, appaccess.NewAccess(provider, st, "")), ha
}

const apiPolicyDoc = `{
	// comments are accepted
	"groups": {"admin": ["kazw"], "agent-operations": ["ops"], "bots": []},
	"combine": [
		{"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["group:agent-operations"], "capabilities": ["policy:onboard"]},
	],
}`

func TestPolicyAPI_TwoTierBoundary(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	expect := func(want int, user, method, path, body string) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want {
			t.Errorf("%s %s %s = %d, want %d: %s", user, method, path, got, want, resp)
		}
		return resp
	}

	// Empty database: only the bootstrap admin can act.
	expect(403, "kazw", "GET", "/policy", "")
	expect(403, "ops", "PUT", "/policy", apiPolicyDoc)
	expect(409, "root", "POST", "/policy/groups", `{"name":"x"}`)
	expect(200, "root", "PUT", "/policy", apiPolicyDoc)

	// Delegated onboarding.
	expect(200, "ops", "GET", "/policy", "")
	expect(403, "bot", "GET", "/policy", "")
	expect(201, "ops", "POST", "/policy/groups", `{"name":"team"}`)
	expect(200, "ops", "PUT", "/policy/groups/team/members/new-agent", "")
	expect(201, "ops", "POST", "/policy/rules", `{"repo":"work/*","principals":["group:team"],"capabilities":["repo:write"],"branches":["feat/*"]}`)
	expect(200, "ops", "DELETE", "/policy/groups/team/members/new-agent", "")

	// Every escalation is refused.
	rev := func() string {
		var out struct {
			Revision json.Number `json:"revision"`
		}
		if err := json.Unmarshal([]byte(expect(200, "ops", "GET", "/policy", "")), &out); err != nil {
			t.Fatal(err)
		}
		return out.Revision.String()
	}
	before := rev()
	query := "?expected_revision=" + before
	star := `{"repo":"*","principals":["new-agent"],"capabilities":["*"]}`
	for _, c := range [][3]string{
		{"PUT", "/policy", apiPolicyDoc},
		{"POST", "/policy/rollback", `{"revision":1}`},
		{"PUT", "/policy/groups/admin/members/new-agent", ""},
		{"DELETE", "/policy/groups/admin/members/kazw", ""},
		{"DELETE", "/policy/groups/admin", ""},
		{"PUT", "/policy/groups/agent-operations/members/new-agent", ""},
		{"PUT", "/policy/groups/team/members/root", ""},
		{"PUT", "/policy/groups/team/members/ops", ""},
		{"POST", "/policy/rules", star},
		{"POST", "/policy/rules", `{"repo":"*","principals":["new-agent"],"capabilities":["policy:admin"]}`},
		{"POST", "/policy/rules", `{"repo":"*","principals":["new-agent"],"capabilities":["policy:onboard"]}`},
		{"PUT", "/policy/rules/0" + query, star},
		{"DELETE", "/policy/rules/0" + query, ""},
		{"DELETE", "/policy/rules/1" + query, ""},
	} {
		expect(403, "ops", c[0], c[1], c[2])
	}
	if after := rev(); after != before {
		t.Errorf("refused calls changed the policy: revision %s -> %s", before, after)
	}

	// A token scoped to repo:read carries no policy rights.
	expect(403, "scoped", "GET", "/policy", "")

	// Concurrency and lockout protection.
	expect(400, "ops", "DELETE", "/policy/rules/2", "")
	expect(409, "ops", "DELETE", "/policy/rules/2?expected_revision=1", "")
	expect(409, "kazw", "PUT", "/policy?expected_revision=1", apiPolicyDoc)
	expect(400, "kazw", "PUT", "/policy", `{"combine":[{"repo":"*","principals":["kazw"],"capabilities":["pr:of-nothing"]}]}`)

	// Super-admin keeps full control, including rollback.
	expect(200, "kazw", "PUT", "/policy/groups/admin/members/second", "")
	expect(200, "kazw", "POST", "/policy/rollback", `{"revision":1}`)
	if body := expect(200, "ops", "GET", "/policy", ""); strings.Contains(body, "second") {
		t.Errorf("rollback did not restore revision 1: %s", body)
	}
	expect(200, "ops", "GET", "/policy/revisions", "")
	expect(200, "ops", "GET", "/policy/revisions/1", "")
	expect(404, "ops", "GET", "/policy/revisions/999", "")
	if body := expect(200, "ops", "POST", "/policy/check", `{"username":"kazw","capability":"policy:admin"}`); !strings.Contains(body, `"allowed":true`) {
		t.Errorf("check: %s", body)
	}

	// Only policy:admin holders learn about bootstrap admins.
	asRoot := `{"username":"root","capability":"repo:write","repo":"work/app"}`
	if body := expect(200, "ops", "POST", "/policy/check", asRoot); !strings.Contains(body, `"allowed":false`) || strings.Contains(body, "bootstrap") {
		t.Errorf("check by policy:onboard: %s", body)
	}
	body := expect(200, "kazw", "POST", "/policy/check", asRoot)
	for _, want := range []string{`"allowed":true`, `"allowed_by_rules":false`, `"bootstrap_admin":true`, "allowed only by --bootstrap-admin"} {
		if !strings.Contains(body, want) {
			t.Errorf("check by policy:admin lacks %s: %s", want, body)
		}
	}

	// Revision notes are bounded.
	long := strings.Repeat("n", policy.MaxNoteLength+1)
	expect(400, "kazw", "PUT", "/policy/groups/admin/members/third?note="+long, "")
	expect(200, "kazw", "PUT", "/policy/groups/admin/members/third?note="+long[1:], "")
}

func TestPolicyAPI_LockoutAndLegacyMode(t *testing.T) {
	// With no policy at all, the legacy fallback never grants policy access.
	call := newPolicyAPI(t, nil)
	for _, c := range [][2]string{{"GET", "/policy"}, {"PUT", "/policy"}, {"GET", "/policy/revisions"}} {
		if code, body := call("kazw", c[0], c[1], apiPolicyDoc); code != http.StatusForbidden {
			t.Errorf("legacy %v = %d, want 403: %s", c, code, body)
		}
	}
}
