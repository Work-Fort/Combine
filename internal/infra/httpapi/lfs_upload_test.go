package web

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func TestLFSBasicUploadChecksContent(t *testing.T) {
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
	router := mux.NewRouter()
	router.HandleFunc("/{repo}/{oid}", func(w http.ResponseWriter, r *http.Request) {
		ctx := config.WithContext(r.Context(), &config.Config{DataPath: dir})
		ctx = domain.WithRepoContext(domain.WithStoreContext(backend.WithContext(ctx, be), st), repo)
		serviceLfsBasicUpload(w, r.WithContext(ctx))
	})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	const content = "the right content"
	p, err := lfs.GeneratePointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	// put announces size bytes and sends body. If that is too short, it closes its
	// side, like a client that breaks off.
	put := func(size int, body string) int {
		t.Helper()
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		length := fmt.Sprintf("Content-Length: %d", size)
		if size < 0 {
			length = "Transfer-Encoding: chunked"
			body = fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(body), body)
		}
		if _, err := fmt.Fprintf(conn, "PUT /app/%s HTTP/1.1\r\nHost: x\r\nContent-Type: application/octet-stream\r\n%s\r\n\r\n%s", p.Oid, length, body); err != nil {
			t.Fatal(err)
		}
		if len(body) < size {
			if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	for _, c := range []struct {
		name, body string
		size, want int
	}{
		{"wrong hash", "the wrong content", len(content), http.StatusUnprocessableEntity},
		{"cut-off body", content[:5], len(content), http.StatusUnprocessableEntity},
		{"short content", content[:5], 5, http.StatusUnprocessableEntity},
		{"empty", "", 0, http.StatusUnprocessableEntity},
		{"no length", content, -1, http.StatusBadRequest},
	} {
		if got := put(c.size, c.body); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
		if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 0 {
			t.Errorf("%s: recorded %d objects, %v", c.name, len(objs), err)
		}
		if files := filesIn(t, filepath.Join(dir, "lfs")); len(files) != 0 {
			t.Errorf("%s: left %v", c.name, files)
		}
	}

	if got := put(len(content), content); got != http.StatusOK {
		t.Fatalf("good upload: status %d", got)
	}
	obj, err := st.GetLFSObjectByOid(t.Context(), repo.ID, p.Oid)
	if err != nil || obj.Size != int64(len(content)) {
		t.Errorf("recorded %+v, %v", obj, err)
	}
	files := filesIn(t, filepath.Join(dir, "lfs"))
	if len(files) != 1 || !strings.HasSuffix(files[0], filepath.Join("objects", p.RelativePath())) {
		t.Fatalf("files = %v", files)
	}
	if got, err := os.ReadFile(files[0]); err != nil || string(got) != content {
		t.Errorf("stored %q, %v", got, err)
	}
}

func filesIn(t *testing.T, dir string) (files []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
		}
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return files
}
