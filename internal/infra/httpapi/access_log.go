package web

import (
	"net/http"
	"strings"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/infra/accesslog"
	git "github.com/Work-Fort/Combine/internal/infra/gitutil"
)

// withAccessLog records each request to a Git or LFS route.
func withAccessLog(logger *log.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entry := &accesslog.Entry{
			Transport: accesslog.HTTP,
			Client:    r.RemoteAddr,
			Operation: httpOperation(r),
			Repo:      mux.Vars(r)["repo"],
		}
		writer := &logWriter{code: http.StatusOK, ResponseWriter: w}
		result := accesslog.Error // unless the handler returns
		defer func() { entry.Record(logger, result) }()

		next.ServeHTTP(writer, r.WithContext(accesslog.WithContext(r.Context(), entry)))

		switch {
		case writer.code < http.StatusBadRequest:
			result = accesslog.OK
		case writer.code < http.StatusInternalServerError:
			result = accesslog.Refused
		}
	})
}

// httpOperation names the operation of a request to one of gitRoutes. The batch
// handler replaces the name once it has read the request.
func httpOperation(r *http.Request) string {
	vars := mux.Vars(r)
	switch git.Service(vars["service"]) {
	case git.UploadPackService:
		return accesslog.Fetch
	case git.ReceivePackService:
		return accesslog.Push
	case git.UploadArchiveService:
		return accesslog.Archive
	}

	file, isLFS := strings.CutPrefix(vars["file"], "info/lfs/")
	switch {
	case !isLFS && file == "info/refs":
		switch git.Service(r.URL.Query().Get("service")) {
		case git.UploadPackService:
			return accesslog.FetchRefs
		case git.ReceivePackService:
			return accesslog.PushRefs
		}
		return accesslog.ReadFile
	case !isLFS:
		return accesslog.ReadFile
	case file == "objects/batch":
		return accesslog.Batch
	case file == "objects/basic/verify" && r.Method == http.MethodPost:
		return accesslog.Verify
	case strings.HasPrefix(file, "objects/basic/") && r.Method == http.MethodPut:
		return accesslog.Upload
	case strings.HasPrefix(file, "objects/basic/"):
		return accesslog.Download
	case strings.HasSuffix(file, "/unlock"):
		return accesslog.Unlock
	case file == "locks" && r.Method == http.MethodPost:
		return accesslog.Lock
	default:
		return accesslog.ListLocks
	}
}
