package web

import (
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/arcade"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const (
	// bundleContract names the web bundle API in the service manifest, and
	// bundleBasePath is where it is served.
	bundleContract = "workfort.combine.v1.web-bundle"
	bundleBasePath = "/api/v1/bundles"

	// userSubjectHeader carries the OIDC subject of the user that a service
	// reads a bundle for.
	userSubjectHeader = "X-WorkFort-User-Subject"
)

// bundleFileHandler passes requests for bundle files and covers to plain and all others to
// compressed. Compressing would break ranges, lengths and ETags. The router
// would redirect a path with "." or ".." segments; for a file it is unknown.
func bundleFileHandler(plain, compressed http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case !strings.HasPrefix(p, bundleBasePath+"/files/") && !strings.HasPrefix(p, bundleBasePath+"/covers/"):
			compressed.ServeHTTP(w, r)
		case path.Clean(p) != strings.TrimSuffix(p, "/"):
			writeBundleError(w, r, bundles.ErrNotFound)
		default:
			plain.ServeHTTP(w, r)
		}
	})
}

// authorizeBundleRead requires a service with bundle:read for the app in the URL
// that may act for users, and a user who may open the build now.
func authorizeBundleRead(w http.ResponseWriter, r *http.Request) (domain.GameBuild, bool) {
	vars := mux.Vars(r)
	build := domain.GameBuild{ProjectID: vars["project"], GameID: vars["app"], Digest: vars["digest"]}
	if !checkBundlePolicy(w, r, policy.CapBundleRead, build.ProjectID, build.GameID) {
		return build, false
	}
	subject := r.Header.Values(userSubjectHeader)
	if len(subject) != 1 || subject[0] == "" {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: userSubjectHeader + " must name the user once"})
		return build, false
	}
	caller, _ := auth.IdentityFromContext(r.Context())
	access := arcade.FromContext(r.Context())
	user, err := access.Player(r.Context(), caller, subject[0])
	if err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return build, false
	}
	ok, err := access.MayOpen(r.Context(), user, build)
	if err == nil && !ok {
		err = bundles.ErrNotFound
	}
	if err != nil {
		writeBundleError(w, r, err)
		return build, false
	}
	return build, true
}

func handleGetBundleManifest(w http.ResponseWriter, r *http.Request) {
	build, ok := authorizeBundleRead(w, r)
	if !ok {
		return
	}
	m, err := backend.FromContext(r.Context()).Bundles().Manifest(r.Context(), build.ProjectID, build.GameID, build.Digest)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	writeProto(w, r, http.StatusOK, m)
}

func handleGetBundleFile(w http.ResponseWriter, r *http.Request) {
	build, ok := authorizeBundleRead(w, r)
	if !ok {
		return
	}
	f, err := backend.FromContext(r.Context()).Bundles().OpenFile(r.Context(), build.ProjectID, build.GameID, build.Digest, mux.Vars(r)["path"])
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	defer f.Close()
	serveBundleFile(w, r, f)
}

// handleGetBundleCover serves the cover of a build to the signed-in user, by
// their own access. It is the only bundle route for browsers. Whatever the
// reason, there is no cover for those who may not see it.
func handleGetBundleCover(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	build := domain.GameBuild{ProjectID: vars["project"], GameID: vars["app"], Digest: vars["digest"]}
	caller, _ := auth.IdentityFromContext(r.Context())
	access := arcade.FromContext(r.Context())
	user, err := access.Player(r.Context(), caller, "")
	if err != nil {
		writeBundleError(w, r, bundles.ErrNotFound)
		return
	}
	ok, err := access.MayOpen(r.Context(), user, build)
	if err == nil && !ok {
		err = bundles.ErrNotFound
	}
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	f, err := backend.FromContext(r.Context()).Bundles().OpenCover(r.Context(), build.ProjectID, build.GameID, build.Digest)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	defer f.Close()
	serveBundleFile(w, r, f)
}

func serveBundleFile(w http.ResponseWriter, r *http.Request, f *bundles.File) {
	h := w.Header()
	h.Set("Content-Type", f.MediaType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", `"`+f.SHA256+`"`)
	// Access can end at any time, so a cache must ask again.
	h.Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, "", time.Time{}, f)
}
