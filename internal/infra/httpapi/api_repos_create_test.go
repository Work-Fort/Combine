package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestCreateRepoWithUpstreamAPI(t *testing.T) {
	f := fake.New()
	f.Put(domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "taken"}, domain.ForgeRepoSettings{}, nil)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("ghp_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := openTestStore(t)
	if err := st.SetSetting(t.Context(), domain.SettingUpstreamTokenFiles, "acme="+tokenFile); err != nil {
		t.Fatal(err)
	}
	tokens := settings.New(st, nil, log.Default()).WithUpstreamTokenDir(filepath.Dir(tokenFile))
	call := newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Settings: tokens}, log.Default())
	expect := func(want int, user, method, path, body, contains string) {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want || !strings.Contains(resp, contains) {
			t.Errorf("%s %s %s %s = %d, want %d containing %q: %s", user, method, path, body, got, want, contains, resp)
		}
	}

	// bot may administer org/* repos but not create forge repositories,
	// kazw the reverse; ops may do both.
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["*"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:read", "repo:admin", "repo:forge_admin"]},
		{"repo": "org/*", "principals": ["kazw"], "capabilities": ["repo:forge_admin"]}
	]}`, "")

	// Without upstream, creation is local and its response flat, as before;
	// tracking fields need upstream.
	expect(201, "bot", "POST", "/repos", `{"name":"org/local","project_name":"p"}`, `"name":"org/local"`)
	expect(400, "bot", "POST", "/repos", `{"name":"org/x","sync_mode":"auto"}`, "sync_mode needs upstream")
	expect(400, "bot", "POST", "/repos", `{"name":"org/x","public_branches":["main"]}`, "public_branches needs upstream")

	// Both repo:admin and repo:forge_admin are needed.
	expect(403, "bot", "POST", "/repos", `{"name":"org/new","upstream":"acme/new"}`, "repo:forge_admin")
	expect(403, "kazw", "POST", "/repos", `{"name":"org/new","upstream":"acme/new"}`, "")
	if n := len(f.Created()); n != 0 {
		t.Fatalf("forge created %d repositories for refused requests", n)
	}

	expect(400, "ops", "POST", "/repos", `{"name":"org/new","upstream":"https://github.com/acme/new"}`, "OWNER/REPO")
	expect(400, "ops", "POST", "/repos", `{"name":"org/new","upstream":"acme/new.git"}`, ".git")
	expect(400, "ops", "POST", "/repos", `{"name":"org/new","upstream":"acme/new","sync_mode":"sometimes"}`, "sync_mode")
	expect(409, "ops", "POST", "/repos", `{"name":"org/local","upstream":"acme/new"}`, "already exists")
	expect(409, "ops", "POST", "/repos", `{"name":"org/taken","upstream":"acme/taken"}`, "combine repos import org/taken")
	expect(502, "ops", "POST", "/repos", `{"name":"org/other","upstream":"other/new"}`, "upstream token")
	if n := len(f.Created()); n != 0 {
		t.Errorf("forge created %d repositories, want none", n)
	}
}
