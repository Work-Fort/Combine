package web

import (
	"encoding/json"
	"fmt"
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
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// Rules that limit repo:write to branches also limit locks, but not uploads.
func TestLFSLocksFollowBranchLimits(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	dir := t.TempDir()
	be := backend.New(t.Context(), st, backend.BackendConfig{
		RepoDir: filepath.Join(dir, "repos"), DataDir: dir, GitRefFormat: git.RefFormatFiles,
	}, log.New(io.Discard))
	repo, err := be.CreateRepository(t.Context(), "app", nil, domain.RepoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pol, err := policy.Parse([]byte(`{"combine": [
		{"repo": "app", "principals": ["limited"], "capabilities": ["repo:read", "repo:write"], "branches": ["feat/*"]},
		{"repo": "app", "principals": ["free"], "capabilities": ["repo:read", "repo:write"]},
		{"repo": "app", "principals": ["star"], "capabilities": ["repo:read", "repo:write"], "branches": ["*"]},
		{"repo": "app", "principals": ["admin"], "capabilities": ["repo:read", "repo:write", "repo:admin"]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(t.Context(), st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}

	tokens, ids := map[string]auth.Identity{}, map[string]string{}
	for _, who := range []string{"limited", "free", "star", "admin"} {
		tokens[who] = auth.Identity{Subject: who, Username: who, Name: who, AuthMethod: "oidc"}
		id, err := st.UpsertIdentity(t.Context(), who, who, who, domain.IdentityTypeUser)
		if err != nil {
			t.Fatal(err)
		}
		ids[who] = id.ID
	}
	cfg := config.DefaultConfig()
	cfg.DataPath = dir
	cfg.LFS.Enabled = true
	cfg.SSH.KeyPath = filepath.Join(dir, "host")
	base := config.WithContext(t.Context(), cfg)
	base = log.WithContext(backend.WithContext(domain.WithStoreContext(base, st), be), log.New(io.Discard))
	base = WithHTTPAuthContext(base, NewHTTPAuth(HTTPAuthOptions{OIDCValidator: &mapTokenValidator{tokens}, Store: st}))
	withPolicy := policy.WithProviderContext(base, policy.NewProvider(st, nil, policy.Bootstrap{}))
	router := mux.NewRouter()
	GitController(t.Context(), router)

	ctx := withPolicy
	call := func(who, method, path, body string) (int, string) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, "/app.git/info/lfs/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+who)
		r.Header.Set("Accept", lfs.MediaType)
		r.Header.Set("Content-Type", lfs.MediaType)
		if method == http.MethodPut {
			r.Header.Set("Content-Type", "application/octet-stream")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	withRef := func(body, ref string) string {
		if ref == "" {
			return "{" + body + "}"
		}
		if body != "" {
			body += ","
		}
		return fmt.Sprintf(`{%s"ref":{"name":%q}}`, body, ref)
	}
	// hold stores a lock without asking the server.
	paths := 0
	hold := func(who, ref string) *domain.LFSLock {
		t.Helper()
		paths++
		path := fmt.Sprintf("held-%d.bin", paths)
		if err := st.CreateLFSLockForIdentity(t.Context(), repo.ID, ids[who], path, ref); err != nil {
			t.Fatal(err)
		}
		lock, err := st.GetLFSLockForPath(t.Context(), repo.ID, path)
		if err != nil {
			t.Fatal(err)
		}
		return lock
	}
	exists := func(id int64) bool {
		_, err := st.GetLFSLockByID(t.Context(), id)
		return err == nil
	}
	unlock := func(who string, lock *domain.LFSLock, body string) (int, string) {
		t.Helper()
		return call(who, "POST", "locks/"+strconv.FormatInt(lock.ID, 10)+"/unlock", body)
	}
	// refused checks for the LFS error format with a reason that names what.
	refused := func(name string, code int, body, what string) {
		t.Helper()
		var e lfs.ErrorResponse
		if err := json.Unmarshal([]byte(body), &e); err != nil || code != http.StatusForbidden || !strings.Contains(e.Message, what) {
			t.Errorf("%s: %d %s, want 403 with %q", name, code, body, what)
		}
	}

	const feature, master, tag = "refs/heads/feat/x", "refs/heads/master", "refs/tags/v1"
	for _, who := range []string{"limited", "free", "star"} {
		for _, ref := range []string{feature, master, tag, ""} {
			allowed := who != "limited" || ref == feature
			name, what := who+" on "+strconv.Quote(ref), ref
			if ref == "" {
				what = "without a ref"
			}

			path := who + ref + ".bin"
			code, body := call(who, "POST", "locks", withRef(`"path":"`+path+`"`, ref))
			_, err := st.GetLFSLockForPath(t.Context(), repo.ID, path)
			if allowed && (code != http.StatusCreated || err != nil) {
				t.Errorf("lock by %s: %d %s, %v", name, code, body, err)
			} else if !allowed {
				refused("lock by "+name, code, body, what)
				if err == nil {
					t.Errorf("lock by %s was stored", name)
				}
			}

			// The ref of the request.
			lock := hold(who, feature)
			code, body = unlock(who, lock, withRef("", ref))
			if allowed && code != http.StatusOK {
				t.Errorf("unlock by %s: %d %s", name, code, body)
			} else if !allowed {
				refused("unlock by "+name, code, body, what)
			}
			if exists(lock.ID) == allowed {
				t.Errorf("unlock by %s: lock exists = %t", name, allowed)
			}

			// The ref that the lock was made for. Without one, only the request counts.
			lock = hold(who, ref)
			allowed = allowed || ref == ""
			code, body = unlock(who, lock, withRef("", feature))
			if allowed && code != http.StatusOK {
				t.Errorf("unlock by %s, made for it: %d %s", name, code, body)
			} else if !allowed {
				refused("unlock by "+name+", made for it", code, body, what)
			}
			if exists(lock.ID) == allowed {
				t.Errorf("unlock by %s, made for it: lock exists = %t", name, allowed)
			}
		}
	}

	// Force needs repo:admin, whatever the ref.
	lock := hold("free", master)
	for _, who := range []string{"limited", "free"} {
		code, body := unlock(who, lock, withRef(`"force":true`, feature))
		refused("forced unlock by "+who, code, body, "admin access required")
	}
	if code, body := unlock("admin", lock, `{"force":true}`); code != http.StatusOK || exists(lock.ID) {
		t.Errorf("forced unlock by the admin: %d %s", code, body)
	}

	// Listing and uploads stay open to a limited caller.
	if code, body := call("limited", "GET", "locks", ""); code != http.StatusOK {
		t.Errorf("list: %d %s", code, body)
	}
	if code, body := call("limited", "POST", "locks/verify", withRef("", master)); code != http.StatusOK {
		t.Errorf("verify: %d %s", code, body)
	}
	const content = "some content"
	p, err := lfs.GeneratePointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	batch := fmt.Sprintf(`"operation":"upload","objects":[{"oid":%q,"size":%d}]`, p.Oid, p.Size)
	if code, body := call("limited", "POST", "objects/batch", withRef(batch, master)); code != http.StatusOK || !strings.Contains(body, `"upload"`) {
		t.Errorf("batch: %d %s", code, body)
	}
	if code, body := call("limited", "PUT", "objects/basic/"+p.Oid, content); code != http.StatusOK {
		t.Errorf("upload: %d %s", code, body)
	}

	// Without a policy, locks need no ref.
	ctx = base
	if err := st.AddCollabByIdentityAndRepo(t.Context(), ids["limited"], "app", domain.ReadWriteAccess); err != nil {
		t.Fatal(err)
	}
	if code, body := call("limited", "POST", "locks", `{"path":"legacy.bin"}`); code != http.StatusCreated {
		t.Errorf("lock without a policy: %d %s", code, body)
	}
	if code, body := unlock("limited", hold("limited", master), `{}`); code != http.StatusOK {
		t.Errorf("unlock without a policy: %d %s", code, body)
	}
}
