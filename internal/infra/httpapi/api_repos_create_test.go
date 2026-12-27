package web

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/tokenfile"
	"github.com/Work-Fort/Combine/tests/testports"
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
	tokens := settings.New(st, nil, log.Default()).WithUpstreamTokenDir(filepath.Dir(tokenFile), tokenfile.Reader{})
	call := newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir()), Settings: tokens}, log.Default())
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

// snapshot returns the mode and content of every file below dir.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		var content []byte
		if info.Mode().IsRegular() {
			if content, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		files[path] = info.Mode().String() + " " + string(content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestCreateRepoRefused(t *testing.T) {
	st := openTestStore(t)
	repoDir := t.TempDir()
	call := newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{Ports: testports.Repos(repoDir)}, log.Default())
	create := func(want int, body, contains string) {
		t.Helper()
		if got, resp := call("root", "POST", "/repos", body); got != want || !strings.Contains(resp, contains) {
			t.Errorf("create %s = %d, want %d containing %q: %s", body, got, want, contains, resp)
		}
	}

	create(201, `{"name":"org/app","description":"first","project_name":"p"}`, `"name":"org/app"`)

	// Give the repository a commit.
	work := t.TempDir()
	runGit(t, work, "init", "-b", "main")
	runGit(t, work, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-m", "one")
	runGit(t, work, "push", filepath.Join(repoDir, "org", "app.git"), "main")

	files := snapshot(t, repoDir)
	repos, err := st.ListRepos(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	const exists = `{"error":"repository already exists"}`
	create(409, `{"name":"org/app","description":"second","private":true,"project_name":"q"}`, exists)
	create(409, `{"name":"/org/app.git"}`, exists)
	create(400, `{"name":"org/a pp"}`, "repo can only contain")
	create(400, `{"name":"org/app.git/x"}`, "can end in .git")
	create(400, `{"name":"/"}`, "repo cannot be empty")

	if got := snapshot(t, repoDir); !reflect.DeepEqual(got, files) {
		t.Errorf("refused creates changed the files: %d entries, want %d", len(got), len(files))
	}
	got, err := st.ListRepos(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, repos) {
		t.Errorf("refused creates changed the database: %+v, want %+v", got, repos)
	}
}

func TestCreateRepoServerError(t *testing.T) {
	// The repository directory can't be made below a file.
	repoDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(repoDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	call := newPolicyAPIWith(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Ports: testports.Repos(repoDir)}, log.New(&logs))
	got, resp := call("root", "POST", "/repos", `{"name":"org/app"}`)
	if got != 500 || strings.TrimSpace(resp) != `{"error":"failed to create repository"}` {
		t.Errorf("create = %d %s, want a generic 500", got, resp)
	}
	if !strings.Contains(logs.String(), "create repository failed") {
		t.Errorf("the error was not logged: %s", logs.String())
	}
}
