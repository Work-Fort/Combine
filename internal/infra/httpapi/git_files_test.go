package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testports"
)

// The files of a repository are served, but nothing that a link outside leads to.
func TestGitFilesStayInRepository(t *testing.T) {
	st := openTestStore(t)
	dir := t.TempDir()
	be := backend.New(t.Context(), st, backend.BackendConfig{
		Ports: testports.New(dir), GitRefFormat: domain.RefFormatFiles,
	}, log.New(io.Discard))
	owner, err := st.UpsertIdentity(t.Context(), "id-owner", "owner", "owner", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.CreateRepository(t.Context(), "app", owner, domain.RepoOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.DataPath = dir
	web := NewHTTPAuth(HTTPAuthOptions{Store: st})
	router := mux.NewRouter()
	GitController(t.Context(), router)
	get := func(path, byteRange string) *httptest.ResponseRecorder {
		ctx := log.WithContext(backend.WithContext(domain.WithStoreContext(config.WithContext(t.Context(), cfg), st), be), log.New(io.Discard))
		r := httptest.NewRequestWithContext(WithHTTPAuthContext(ctx, web), http.MethodGet, "/app.git/"+path, nil)
		if byteRange != "" {
			r.Header.Set("Range", byteRange)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	const content, secret = "some content\n", "outside-secret"
	repo := filepath.Join(dir, "repos", "app.git")
	hash := strings.Repeat("a", 38)
	pack := "pack-" + strings.Repeat("b", 40)
	types := map[string]string{
		"HEAD":                           "text/plain",
		"objects/info/packs":             "text/plain",
		"objects/info/alternates":        "text/plain",
		"objects/aa/" + hash:             "application/x-git-loose-object",
		"objects/pack/" + pack + ".pack": "application/x-git-packed-objects",
		"objects/pack/" + pack + ".idx":  "application/x-git-packed-objects-toc",
	}
	outside := filepath.Join(dir, "outside")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, path string) {
		t.Helper()
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}

	for path, contentType := range types {
		file := filepath.Join(repo, path)
		write(file, content)
		w := get(path, "")
		h := w.Header()
		if w.Code != http.StatusOK || w.Body.String() != content || !strings.HasPrefix(h.Get("Content-Type"), contentType) ||
			h.Get("Content-Length") != strconv.Itoa(len(content)) || h.Get("Last-Modified") == "" {
			t.Errorf("%s: %d %q %v", path, w.Code, w.Body, h)
		}
		if w := get(path, "bytes=5-11"); w.Code != http.StatusPartialContent || w.Body.String() != "content" {
			t.Errorf("part of %s: %d %q", path, w.Code, w.Body)
		}

		// The same path, but it or its directory is a link.
		write(filepath.Join(outside, filepath.Base(path)), secret)
		up, err := filepath.Rel(filepath.Dir(file), outside)
		if err != nil {
			t.Fatal(err)
		}
		targets := map[string]func(){
			"absolute link": func() { link(filepath.Join(outside, filepath.Base(path)), file) },
			"relative link": func() { link(filepath.Join(up, filepath.Base(path)), file) },
		}
		for name, set := range targets {
			set()
			if w := get(path, ""); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), secret) {
				t.Errorf("%s at %s: %d %q", name, path, w.Code, w.Body)
			}
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
		write(file, content)
	}

	link(outside, filepath.Join(repo, "objects", "info"))
	if w := get("objects/info/packs", ""); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), secret) {
		t.Errorf("linked directory: %d %q", w.Code, w.Body)
	}
	// Without a service, Git's own list of refs is a file too.
	link(outside, filepath.Join(repo, "info"))
	write(filepath.Join(outside, "refs"), secret)
	if w := get("info/refs", ""); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), secret) {
		t.Errorf("linked info: %d %q", w.Code, w.Body)
	}
}
