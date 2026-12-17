package web

import (
	"net/http"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

const statusHeadlessUI = 267

// uiManifest is Combine's service discovery manifest returned by
// GET /ui/health. NotificationPath is deliberately left unset: Combine has no
// notification endpoint.
var uiManifest = &commonv1.ServiceManifest{
	Name:    "combine",
	Label:   "Combine",
	Route:   "/combine",
	Display: "menu",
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
	body, err := wire.Marshal(uiManifest)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "marshal manifest"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusHeadlessUI)
	w.Write(body) //nolint: errcheck
}
