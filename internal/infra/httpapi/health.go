package web

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"strings"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/version"
	webui "github.com/Work-Fort/Combine/web"
)

const (
	uiName    = "combine"
	uiLabel   = "Combine"
	uiRoute   = "/combine"
	uiDisplay = "menu"
)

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

// embeddedUI returns the Vite output embedded with -tags ui, rooted at dist.
// Without the tag the returned FS is empty.
func embeddedUI() fs.FS {
	sub, err := fs.Sub(webui.Dist, "dist")
	if err != nil {
		return webui.Dist
	}
	return sub
}

// registerUIRoutes mounts GET /ui/health and the static UI at /ui/* on
// router, unauthenticated. fsys is rooted at the Vite output directory.
// Without remoteEntry.js, /ui/health answers 503 with status "unavailable"
// (service reachable, UI not built) and /ui/* answers 404.
func registerUIRoutes(router *mux.Router, fsys fs.FS, ver string) {
	hasRemoteEntry := uiFileExists(fsys, "remoteEntry.js")
	ver = strings.TrimSpace(ver)
	if ver == "" {
		ver = "dev"
	}

	status, code := "unavailable", http.StatusServiceUnavailable
	m := &commonv1.ServiceManifest{
		Name:    uiName,
		Label:   uiLabel,
		Route:   uiRoute,
		Display: uiDisplay,
		Version: &ver,
		Status:  &status,
	}
	if hasRemoteEntry {
		status, code = "ok", http.StatusOK
		if h := computeUIHash(fsys); h != "" {
			m.UiHash = &h
		}
	}
	body, err := wire.Marshal(m)
	if err != nil {
		// Only reachable on a programming error; fail at startup.
		panic("ui/health: marshal service manifest: " + err.Error())
	}

	router.HandleFunc("/ui/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(code)
		_, _ = w.Write(body)
	}).Methods(http.MethodGet, http.MethodHead)

	if !hasRemoteEntry {
		router.PathPrefix("/ui/").HandlerFunc(renderNotFound)
		return
	}

	fileServer := http.StripPrefix("/ui/", http.FileServer(http.FS(fsys)))
	router.PathPrefix("/ui/").Methods(http.MethodGet, http.MethodHead).HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/ui/")
		isAsset := strings.HasPrefix(path, "assets/")
		if isAsset {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		// Unknown non-asset paths (client-side routes) fall back to
		// index.html so a reload on a deep link works.
		if path != "" && path != "index.html" && !isAsset {
			if _, err := fs.Stat(fsys, path); err != nil {
				http.ServeFileFS(w, r, fsys, "index.html")
				return
			}
		}
		fileServer.ServeHTTP(w, r)
	})
	router.PathPrefix("/ui/").HandlerFunc(renderStatus(http.StatusMethodNotAllowed))
}

// computeUIHash is the first 16 hex characters of a SHA-256 over every
// embedded file's path and content, in walk order.
func computeUIHash(fsys fs.FS) string {
	h := sha256.New()
	hasFiles := false
	_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		f, oErr := fsys.Open(path)
		if oErr != nil {
			return nil
		}
		defer f.Close() //nolint: errcheck
		hasFiles = true
		_, _ = io.WriteString(h, path)
		_, _ = h.Write([]byte{0})
		_, _ = io.Copy(h, f)
		_, _ = h.Write([]byte{0})
		return nil
	})
	if !hasFiles {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func uiFileExists(fsys fs.FS, name string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// uiVersion is the server version reported in the UI manifest.
func uiVersion() string { return version.Version }
