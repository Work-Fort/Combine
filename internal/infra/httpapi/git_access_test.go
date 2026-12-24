package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// The Git and LFS routes, without a policy: "open" is public, "secret" is private.
func TestGitRouteAccess(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dir := t.TempDir()
	be := backend.New(t.Context(), st, backend.BackendConfig{
		RepoDir: filepath.Join(dir, "repos"), DataDir: dir, GitRefFormat: git.RefFormatFiles,
	}, log.New(io.Discard))

	keys := map[string]string{}
	ids := map[string]*domain.Identity{}
	for _, name := range []string{"owner", "guest", "banned"} {
		id, err := st.UpsertIdentity(t.Context(), "id-"+name, name, name, domain.IdentityTypeUser)
		if err != nil {
			t.Fatal(err)
		}
		plain, prefix, hash, err := auth.GenerateAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateAPIKey(t.Context(), &domain.APIKey{IdentityID: id.ID, Name: "k", KeyPrefix: prefix, KeyHash: hash}); err != nil {
			t.Fatal(err)
		}
		keys[name], ids[name] = plain, id
	}
	repos := map[string]*domain.Repo{}
	for name, private := range map[string]bool{"open": false, "secret": true, "mine": false} {
		owner := ids["owner"]
		if name == "mine" {
			owner = ids["guest"]
		}
		if repos[name], err = be.CreateRepository(t.Context(), name, owner, domain.RepoOptions{Private: private}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddCollabByIdentityAndRepo(t.Context(), ids["banned"].ID, "secret", domain.NoAccess); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateLFSLockForIdentity(t.Context(), repos["secret"].ID, ids["owner"].ID, "plans/launch.bin", ""); err != nil {
		t.Fatal(err)
	}
	lock, err := st.GetLFSLockForPath(t.Context(), repos["secret"].ID, "plans/launch.bin")
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.DataPath = dir
	cfg.LFS.Enabled = true
	cfg.SSH.KeyPath = filepath.Join(dir, "host")
	web := NewHTTPAuth(HTTPAuthOptions{Store: st})
	router := mux.NewRouter()
	GitController(t.Context(), router)

	call := func(who, method, target, body string) (int, string) {
		t.Helper()
		ctx := config.WithContext(t.Context(), cfg)
		ctx = log.WithContext(backend.WithContext(domain.WithStoreContext(ctx, st), be), log.New(io.Discard))
		r := httptest.NewRequestWithContext(WithHTTPAuthContext(ctx, web), method, target, strings.NewReader(body))
		if strings.Contains(target, "/objects/basic/") {
			r.Header.Set("Content-Type", "application/octet-stream")
		} else {
			r.Header.Set("Content-Type", lfs.MediaType)
			r.Header.Set("Accept", lfs.MediaType)
		}
		if who != "" {
			r.SetBasicAuth("x", keys[who])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}

	const content = "some content"
	p, err := lfs.GeneratePointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("the query can't choose the checks", func(t *testing.T) {
		for _, who := range []string{"", "guest"} {
			for _, q := range []string{"", "?service=git-upload-pack", "?service=git-upload-archive"} {
				if code, body := call(who, "PUT", "/open.git/info/lfs/objects/basic/"+p.Oid+q, content); code != http.StatusForbidden {
					t.Errorf("%q uploads with %q: %d %s", who, q, code, body)
				}
				if code, body := call(who, "POST", "/open.git/info/lfs/locks"+q, `{"path":"a"}`); code != http.StatusForbidden {
					t.Errorf("%q locks with %q: %d %s", who, q, code, body)
				}
			}
		}
		if code, body := call("owner", "PUT", "/open.git/info/lfs/objects/basic/"+p.Oid, content); code != http.StatusOK {
			t.Errorf("owner uploads: %d %s", code, body)
		}
		if code, body := call("", "GET", "/open.git/info/refs?service=git-upload-pack", ""); code != http.StatusOK || !strings.Contains(body, "git-upload-pack") {
			t.Errorf("public fetch: %d %q", code, body)
		}
		if code, _ := call("", "GET", "/open.git/info/refs?service=git-receive-pack", ""); code != http.StatusUnauthorized {
			t.Errorf("anonymous push: %d", code)
		}
	})

	t.Run("a lock conflict names the holder", func(t *testing.T) {
		if err := st.CreateLFSLockForIdentity(t.Context(), repos["mine"].ID, ids["owner"].ID, "big.bin", ""); err != nil {
			t.Fatal(err)
		}
		held, err := st.GetLFSLockForPath(t.Context(), repos["mine"].ID, "big.bin")
		if err != nil {
			t.Fatal(err)
		}
		code, body := call("guest", "POST", "/mine.git/info/lfs/locks", `{"path":"big.bin"}`)
		var resp lfs.LockResponse
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("%d %s: %v", code, body, err)
		}
		if code != http.StatusConflict || resp.Lock.Path != "big.bin" || resp.Lock.Owner.Name != "owner" || !resp.Lock.LockedAt.Equal(held.CreatedAt) {
			t.Errorf("%d %s", code, body)
		}
		if code, body := call("guest", "POST", "/mine.git/info/lfs/locks/"+resp.Lock.ID+"/unlock", `{}`); code != http.StatusForbidden {
			t.Errorf("unlock: %d %s", code, body)
		}
		if _, err := st.GetLFSLockByID(t.Context(), held.ID); err != nil {
			t.Errorf("lock after a refused unlock: %v", err)
		}
	})

	t.Run("a push creates a missing repository", func(t *testing.T) {
		if code, body := call("guest", "GET", "/new.git/info/refs?service=git-receive-pack", ""); code != http.StatusOK || !strings.Contains(body, "git-receive-pack") {
			t.Errorf("%d %q", code, body)
		}
	})

	t.Run("locks of other repositories", func(t *testing.T) {
		id := strconv.FormatInt(lock.ID, 10)
		if code, body := call("guest", "GET", "/mine.git/info/lfs/locks?id="+id, ""); code != http.StatusNotFound || strings.Contains(body, "plans") {
			t.Errorf("lookup: %d %s", code, body)
		}
		if code, body := call("guest", "POST", "/mine.git/info/lfs/locks/"+id+"/unlock", `{}`); code != http.StatusNotFound || strings.Contains(body, "plans") {
			t.Errorf("unlock: %d %s", code, body)
		}
		if code, body := call("owner", "GET", "/secret.git/info/lfs/locks?id="+id, ""); code != http.StatusOK || !strings.Contains(body, "plans/launch.bin") {
			t.Errorf("owner: %d %s", code, body)
		}
	})

	t.Run("a private name looks like a missing one", func(t *testing.T) {
		for _, who := range []string{"", "guest", "banned"} {
			for _, c := range []struct{ method, path string }{
				{"GET", "/%.git/info/refs?service=git-upload-pack"},
				{"GET", "/%.git/info/refs"},
				{"GET", "/%.git/HEAD"},
				{"GET", "/%.git/HEAD?go-get=1"},
				{"POST", "/%.git/git-upload-pack"},
				{"POST", "/%.git/info/lfs/objects/batch"},
				{"POST", "/%.git/info/lfs/objects/batch?go-get=1"},
				{"GET", "/%?go-get=1"},
				{"GET", "/%/sub/package?go-get=1"},
			} {
				ask := func(repo string) (int, string) {
					code, body := call(who, c.method, strings.Replace(c.path, "%", repo, 1), `{}`)
					return code, strings.ReplaceAll(body, repo, "%")
				}
				code, body := ask("secret")
				missing, missingBody := ask("absent")
				if code != missing || body != missingBody || code < 400 || code >= 500 {
					t.Errorf("%q %s %s: private %d %q, missing %d %q", who, c.method, c.path, code, body, missing, missingBody)
				}
			}
		}
		for who, path := range map[string]string{"": "/open/sub/package?go-get=1", "owner": "/secret/sub/package?go-get=1"} {
			if code, body := call(who, "GET", path, ""); code != http.StatusOK || !strings.Contains(body, "go-import") {
				t.Errorf("%q %s: %d %s", who, path, code, body)
			}
		}
		if code, _ := call("owner", "GET", "/secret.git/info/refs?service=git-upload-pack", ""); code != http.StatusOK {
			t.Errorf("owner reads: %d", code)
		}
	})
}
