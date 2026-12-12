package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

func TestHandleUIHealth_HeadlessManifest(t *testing.T) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/ui/health", nil)
	rec := httptest.NewRecorder()

	handleUIHealth(rec, req)

	if rec.Code != statusHeadlessUI {
		t.Fatalf("status = %d, want %d", rec.Code, statusHeadlessUI)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}

	raw := rec.Body.String()
	if !strings.Contains(raw, `"ws_paths":[]`) {
		t.Errorf("raw body %q missing empty \"ws_paths\":[]", raw)
	}
	if strings.Contains(raw, `"notification_path"`) {
		t.Errorf("raw body %q should omit \"notification_path\"", raw)
	}

	var manifest HealthManifest
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if manifest.Name != "combine" {
		t.Errorf("Name = %q, want %q", manifest.Name, "combine")
	}
	if manifest.Label != "Combine" {
		t.Errorf("Label = %q, want %q", manifest.Label, "Combine")
	}
	if manifest.Route != "/combine" {
		t.Errorf("Route = %q, want %q", manifest.Route, "/combine")
	}
	if manifest.Display != "menu" {
		t.Errorf("Display = %q, want %q", manifest.Display, "menu")
	}
	if manifest.SetupMode {
		t.Error("SetupMode = true, want false")
	}
	if manifest.AdminOnly {
		t.Error("AdminOnly = true, want false")
	}
	if len(manifest.WSPaths) != 0 {
		t.Errorf("len(WSPaths) = %d, want 0", len(manifest.WSPaths))
	}
}
