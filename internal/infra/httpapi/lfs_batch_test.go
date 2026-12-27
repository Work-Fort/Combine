package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/domain/lfs"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/storage"
	"github.com/Work-Fort/Combine/tests/testports"
)

// Files without a row are checked before they are recorded, with their real size.
func TestLFSBatchDownloadChecksUnrecordedFiles(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	repo := &domain.Repo{Name: "app"}
	if err := st.CreateRepo(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DataPath: t.TempDir()}
	strg := storage.NewLocalStorage(filepath.Join(cfg.DataPath, "lfs", strconv.FormatInt(repo.ID, 10)))
	const content = "the right content"
	good, err := domain.GenerateLFSPointer(strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	bad := lfs.Pointer{Oid: strings.Repeat("0", 64), Size: good.Size}
	for _, p := range []lfs.Pointer{good, bad} {
		if _, err := strg.Put("objects/"+p.RelativePath(), strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}

	// batch returns the error code for p, or 0 if there is a download link.
	batch := func(p lfs.Pointer) int {
		t.Helper()
		body, err := json.Marshal(lfs.BatchRequest{Operation: lfs.OperationDownload, Objects: []lfs.Pointer{p}})
		if err != nil {
			t.Fatal(err)
		}
		ctx := domain.WithRepoContext(domain.WithStoreContext(config.WithContext(t.Context(), cfg), st), repo)
		ctx = backend.WithContext(ctx, backend.New(ctx, st, backend.BackendConfig{Ports: testports.New(cfg.DataPath)}, nil))
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/app.git/info/lfs/objects/batch", bytes.NewReader(body))
		r.Header.Set("Content-Type", lfs.MediaType)
		r.Header.Set("Accept", lfs.MediaType)
		w := httptest.NewRecorder()
		serviceLfsBatch(w, mux.SetURLVars(r, map[string]string{"repo": "app"}))
		var resp lfs.BatchResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK || len(resp.Objects) != 1 {
			t.Fatalf("status %d, %s, %v", w.Code, w.Body, err)
		}
		if o := resp.Objects[0]; o.Error != nil {
			return o.Error.Code
		} else if o.Actions[lfs.ActionDownload] == nil {
			t.Fatalf("no link: %s", w.Body)
		}
		return 0
	}

	if got := batch(bad); got != http.StatusNotFound {
		t.Errorf("bad file: %d", got)
	}
	if aside, err := strg.List("corrupt"); err != nil || len(aside) != 1 {
		t.Errorf("moved aside: %v, %v", aside, err)
	}
	// A wrong claim is refused and does not become the recorded size.
	if got := batch(lfs.Pointer{Oid: good.Oid, Size: 999}); got != http.StatusUnprocessableEntity {
		t.Errorf("wrong size: %d", got)
	}
	if objs, err := st.ListLFSObjects(t.Context(), repo.ID); err != nil || len(objs) != 1 || objs[0].Oid != good.Oid || objs[0].Size != good.Size {
		t.Errorf("recorded %+v, %v", objs, err)
	}
	if got := batch(good); got != 0 {
		t.Errorf("good file: %d", got)
	}
}
