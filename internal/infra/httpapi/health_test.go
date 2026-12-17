package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gorilla/mux"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

type pingStore struct {
	domain.Store
	pingErr error
}

func (s pingStore) Ping(context.Context) error { return s.pingErr }

func TestHandleHealth_Healthy(t *testing.T) {
	req := httptest.NewRequestWithContext(domain.WithStoreContext(context.Background(), pingStore{}), http.MethodGet, "/v1/health", nil)
	rec := httptest.NewRecorder()

	handleHealth(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}

	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body["status"] != "healthy" {
		t.Errorf("status = %q, want %q", body["status"], "healthy")
	}
}

func TestHandleHealth_Unhealthy(t *testing.T) {
	store := pingStore{pingErr: errors.New("db down")}
	req := httptest.NewRequestWithContext(domain.WithStoreContext(context.Background(), store), http.MethodGet, "/v1/health", nil)
	rec := httptest.NewRecorder()

	handleHealth(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}

	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body["status"] != "unhealthy" {
		t.Errorf("status = %q, want %q", body["status"], "unhealthy")
	}
}

func TestHandleHealth_NilStore(t *testing.T) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/health", nil)
	rec := httptest.NewRecorder()

	handleHealth(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}

	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body["status"] != "unhealthy" {
		t.Errorf("status = %q, want %q", body["status"], "unhealthy")
	}
}

func newUIRouter(fsys fstest.MapFS) *mux.Router {
	r := mux.NewRouter()
	registerUIRoutes(r, fsys, "1.2.3")
	return r
}

func getUI(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeManifest(t *testing.T, rec *httptest.ResponseRecorder) (map[string]any, *commonv1.ServiceManifest) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", cc)
	}
	var keys map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &keys); err != nil {
		t.Fatalf("unmarshal raw body: %v", err)
	}
	for _, k := range []string{"setupMode", "adminOnly", "wsPaths", "notificationPath", "notification_path", "uiHash"} {
		if _, ok := keys[k]; ok {
			t.Errorf("raw body %s must not contain key %q", rec.Body.String(), k)
		}
	}
	var m commonv1.ServiceManifest
	if err := wire.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("wire.Unmarshal manifest: %v", err)
	}
	if m.GetName() != "combine" || m.GetLabel() != "Combine" || m.GetRoute() != "/combine" || m.GetDisplay() != "menu" {
		t.Errorf("manifest = %+v, want combine/Combine//combine/menu", keys)
	}
	if m.GetVersion() != "1.2.3" {
		t.Errorf("Version = %q, want 1.2.3", m.GetVersion())
	}
	return keys, &m
}

func TestUIHealth_UIAbsent(t *testing.T) {
	h := newUIRouter(fstest.MapFS{})

	rec := getUI(t, h, "/ui/health")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	keys, m := decodeManifest(t, rec)
	if m.GetStatus() != "unavailable" {
		t.Errorf("Status = %q, want unavailable", m.GetStatus())
	}
	if _, ok := keys["ui_hash"]; ok {
		t.Errorf("ui_hash must be omitted without an embedded UI: %s", rec.Body.String())
	}

	if rec := getUI(t, h, "/ui/remoteEntry.js"); rec.Code != http.StatusNotFound {
		t.Errorf("GET /ui/remoteEntry.js = %d, want 404", rec.Code)
	}
}

func TestUIHealth_UIPresent(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":         {Data: []byte("<!doctype html><div id=root></div>")},
		"remoteEntry.js":     {Data: []byte("export const get = () => {};")},
		"assets/index-ab.js": {Data: []byte("console.log(1)")},
	}
	h := newUIRouter(fsys)

	rec := getUI(t, h, "/ui/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	keys, m := decodeManifest(t, rec)
	if m.GetStatus() != "ok" {
		t.Errorf("Status = %q, want ok", m.GetStatus())
	}
	hash, _ := keys["ui_hash"].(string)
	if len(hash) != 16 {
		t.Errorf("ui_hash = %q, want 16 hex characters", hash)
	}
	if hash != computeUIHash(fsys) {
		t.Errorf("ui_hash = %q, want %q", hash, computeUIHash(fsys))
	}

	rec = getUI(t, h, "/ui/remoteEntry.js")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("remoteEntry.js: %d %q, want 200 no-cache", rec.Code, rec.Header().Get("Cache-Control"))
	}

	rec = getUI(t, h, "/ui/assets/index-ab.js")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("asset: %d %q, want 200 immutable", rec.Code, rec.Header().Get("Cache-Control"))
	}

	rec = getUI(t, h, "/ui/assets/missing.js")
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing asset = %d, want 404 (no SPA fallback under assets/)", rec.Code)
	}

	rec = getUI(t, h, "/ui/combine/repos/org/repo/pulls/1")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "id=root") {
		t.Errorf("SPA fallback = %d %q, want index.html", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("SPA fallback Cache-Control = %q, want no-cache", cc)
	}
}

func TestComputeUIHash_ChangesWithContent(t *testing.T) {
	a := computeUIHash(fstest.MapFS{"remoteEntry.js": {Data: []byte("a")}})
	b := computeUIHash(fstest.MapFS{"remoteEntry.js": {Data: []byte("b")}})
	if a == b || len(a) != 16 {
		t.Errorf("hashes %q, %q: want distinct 16-char values", a, b)
	}
	if computeUIHash(fstest.MapFS{}) != "" {
		t.Error("empty FS must hash to empty string")
	}
}
