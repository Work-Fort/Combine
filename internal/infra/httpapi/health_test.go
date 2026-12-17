package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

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

	// Exact snake_case field names, no lowerCamelCase keys.
	var keys map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &keys); err != nil {
		t.Fatalf("unmarshal raw body: %v", err)
	}
	want := map[string]string{
		"name":    "combine",
		"label":   "Combine",
		"route":   "/combine",
		"display": "menu",
	}
	for k, v := range want {
		if got, ok := keys[k]; !ok || got != v {
			t.Errorf("key %q = %v (present %v), want %q", k, got, ok, v)
		}
	}
	for _, k := range []string{"setupMode", "adminOnly", "wsPaths", "notificationPath", "notification_path"} {
		if _, ok := keys[k]; ok {
			t.Errorf("raw body %s must not contain key %q", rec.Body.String(), k)
		}
	}

	// Round-trip through the shared Proto contract.
	var manifest commonv1.ServiceManifest
	if err := wire.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("wire.Unmarshal manifest: %v", err)
	}
	if manifest.GetName() != "combine" {
		t.Errorf("Name = %q, want %q", manifest.GetName(), "combine")
	}
	if manifest.GetLabel() != "Combine" {
		t.Errorf("Label = %q, want %q", manifest.GetLabel(), "Combine")
	}
	if manifest.GetRoute() != "/combine" {
		t.Errorf("Route = %q, want %q", manifest.GetRoute(), "/combine")
	}
	if manifest.GetDisplay() != "menu" {
		t.Errorf("Display = %q, want %q", manifest.GetDisplay(), "menu")
	}
	if manifest.GetSetupMode() {
		t.Error("SetupMode = true, want false")
	}
	if manifest.GetAdminOnly() {
		t.Error("AdminOnly = true, want false")
	}
	if len(manifest.GetWsPaths()) != 0 {
		t.Errorf("len(WsPaths) = %d, want 0", len(manifest.GetWsPaths()))
	}
	if manifest.NotificationPath != nil {
		t.Errorf("NotificationPath = %q, want unset", manifest.GetNotificationPath())
	}
}
