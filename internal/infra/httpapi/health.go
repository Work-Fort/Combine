package web

import (
	"net/http"

	"github.com/Work-Fort/Combine/internal/domain"
)

const statusHeadlessUI = 267

// HealthManifest is the service discovery manifest returned by GET /ui/health.
type HealthManifest struct {
	Name             string   `json:"name"`
	Label            string   `json:"label"`
	Route            string   `json:"route"`
	SetupMode        bool     `json:"setup_mode"`
	AdminOnly        bool     `json:"admin_only"`
	Display          string   `json:"display"`
	WSPaths          []string `json:"ws_paths"`
	NotificationPath *string  `json:"notification_path,omitempty"`
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	store := domain.StoreFromContext(r.Context())
	status := "healthy"
	code := http.StatusOK

	if store == nil || store.Ping(r.Context()) != nil {
		status = "unhealthy"
		code = http.StatusServiceUnavailable
	}

	writeJSON(w, code, map[string]string{"status": status})
}

func handleUIHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, statusHeadlessUI, HealthManifest{
		Name:      "combine",
		Label:     "Combine",
		Route:     "/combine",
		SetupMode: false,
		AdminOnly: false,
		Display:   "menu",
		WSPaths:   []string{},
	})
}
