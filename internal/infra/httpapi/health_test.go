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

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/health"
	"github.com/Work-Fort/Combine/internal/domain"
)

type pingStore struct {
	domain.Store
	pingErr error
}

func (s pingStore) Ping(context.Context) error { return s.pingErr }

type healthBody struct {
	Status string `json:"status"`
	Checks []struct {
		Name     string `json:"name"`
		Severity string `json:"severity"`
		Message  string `json:"message"`
	} `json:"checks"`
}

func getHealth(t *testing.T, ctx context.Context) (*httptest.ResponseRecorder, healthBody) {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/health", nil)
	rec := httptest.NewRecorder()
	handleHealth(rec, req)
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}
	var body healthBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body %s: %v", rec.Body.String(), err)
	}
	return rec, body
}

func (b healthBody) severity(name string) string {
	for _, c := range b.Checks {
		if c.Name == name {
			return c.Severity
		}
	}
	return ""
}

func TestHandleHealth_Healthy(t *testing.T) {
	rec, body := getHealth(t, domain.WithStoreContext(context.Background(), pingStore{}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if body.Status != "healthy" || body.severity("db") != "ok" {
		t.Errorf("body = %+v, want healthy with db ok", body)
	}
}

func TestHandleHealth_Unhealthy(t *testing.T) {
	store := pingStore{pingErr: errors.New("dial tcp db.internal:5432: refused")}
	rec, body := getHealth(t, domain.WithStoreContext(context.Background(), store))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if body.Status != "unhealthy" || body.severity("db") != "error" {
		t.Errorf("body = %+v, want unhealthy with db error", body)
	}
	if strings.Contains(rec.Body.String(), "db.internal") {
		t.Errorf("body leaks the database error: %s", rec.Body.String())
	}
}

func TestHandleHealth_NilStore(t *testing.T) {
	rec, body := getHealth(t, context.Background())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if body.Status != "unhealthy" {
		t.Errorf("status = %q, want %q", body.Status, "unhealthy")
	}
}

func TestHandleHealth_StaleBackgroundCheckDegrades(t *testing.T) {
	reg := health.NewRegistry()
	reg.Register("upstream-poller", func(context.Context) domain.HealthResult {
		return domain.HealthResult{Severity: domain.HealthWarning, Message: "1 of 1 repositories have not polled successfully in 15m0s"}
	})
	reg.Register("hive-sync", func(context.Context) domain.HealthResult {
		return domain.HealthResult{Severity: domain.HealthOK}
	})
	ctx := health.WithContext(domain.WithStoreContext(context.Background(), pingStore{}), reg)
	rec, body := getHealth(t, ctx)
	if rec.Code != statusCodeDegraded {
		t.Fatalf("status = %d, want 218", rec.Code)
	}
	if body.Status != "degraded" || body.severity("db") != "ok" || body.severity("upstream-poller") != "warning" || body.severity("hive-sync") != "ok" {
		t.Errorf("body = %+v", body)
	}

	// The database being down still wins.
	ctx = health.WithContext(domain.WithStoreContext(context.Background(), pingStore{pingErr: errors.New("down")}), reg)
	if rec, body := getHealth(t, ctx); rec.Code != http.StatusServiceUnavailable || body.Status != "unhealthy" {
		t.Errorf("db down + stale = %d %q, want 503 unhealthy", rec.Code, body.Status)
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
	if m.GetIcon() != "git-branch" || m.GetCommandsPath() != "/api/v1/commands" || keys["entity_prefixes"] != nil {
		t.Errorf("manifest = %v, want icon git-branch, commands_path /api/v1/commands and no entity_prefixes", keys)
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

// The background tasks register their checks on the server's context after the
// router exists; requests must still see them.
func TestHealth_BackgroundChecksReachRequests(t *testing.T) {
	reg := health.NewRegistry()
	ctx := health.WithContext(domain.WithStoreContext(context.Background(), pingStore{}), reg)
	h := NewContextHandler(ctx)(http.HandlerFunc(handleHealth))
	reg.Register("hive-sync", func(context.Context) domain.HealthResult {
		return domain.HealthResult{Severity: domain.HealthWarning, Message: "stale"}
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/health", nil))
	if rec.Code != statusCodeDegraded {
		t.Errorf("status = %d, want %d", rec.Code, statusCodeDegraded)
	}
	var body healthBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal body %s: %v", rec.Body.String(), err)
	}
	if body.severity("db") != "ok" || body.severity("hive-sync") != "warning" {
		t.Errorf("body = %+v, want db ok and hive-sync warning", body)
	}
}

// The report before it had a Proto type.
func TestHealthStaysPlain(t *testing.T) {
	type check struct {
		Name     string `json:"name"`
		Severity string `json:"severity"`
		Message  string `json:"message,omitempty"`
	}
	type report struct {
		Status string  `json:"status"`
		Checks []check `json:"checks"`
	}
	var reg *health.Registry
	samePlain(t, report{Status: "healthy", Checks: []check{}}, reg.Report(t.Context()))
	fixed := func(severity, message string) health.CheckFunc {
		return func(context.Context) domain.HealthResult {
			return domain.HealthResult{Severity: severity, Message: message}
		}
	}
	samePlain(t, report{Status: "unhealthy", Checks: []check{{"a", "ok", ""}, {"b", "warning", "m"}, {"c", "error", ""}}},
		reg.Report(t.Context(), health.Check{Name: "c", Fn: fixed("bogus", "")}, health.Check{Name: "a", Fn: fixed("ok", "")}, health.Check{Name: "b", Fn: fixed("warning", "m")}))
}

func TestStatusCode(t *testing.T) {
	for status, want := range map[string]int{
		health.StatusHealthy: http.StatusOK, health.StatusDegraded: statusCodeDegraded, health.StatusUnhealthy: http.StatusServiceUnavailable,
	} {
		if got := statusCode(&combinev1.CombineHealth{Status: status}); got != want {
			t.Errorf("%s = %d, want %d", status, got, want)
		}
	}
}
