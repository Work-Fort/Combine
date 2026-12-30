package web

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/storageusage"
	"github.com/Work-Fort/Combine/internal/domain"
)

// storageUsagePath is the same on every WorkFort service, so it isn't below /api/v1.
const storageUsagePath = "/v1/storage/usage"

func registerStorageUsageRoute(r *mux.Router, httpAuth *HTTPAuth) {
	h := httpAuth.Middleware(http.HandlerFunc(handleStorageUsage))
	r.HandleFunc(storageUsagePath, func(w http.ResponseWriter, r *http.Request) {
		// Refusals too: every answer depends on the caller.
		w.Header().Set("Cache-Control", "private, no-store")
		h.ServeHTTP(w, r)
	}).Methods(http.MethodGet)
}

func storageUsageRequest(r *http.Request) (*commonv1.GetStorageUsageRequest, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errors.New("the query is not valid")
	}
	for _, name := range []string{"bucket_kind", "page_size", "page_token"} {
		if len(q[name]) > 1 {
			return nil, errors.New(name + " must be there only once")
		}
	}
	req := &commonv1.GetStorageUsageRequest{BucketKind: q.Get("bucket_kind"), PageToken: q.Get("page_token")}
	if v := q.Get("page_size"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil {
			return nil, errors.New("page_size must be a number")
		}
		req.PageSize = int32(n)
	}
	return req, nil
}

func handleStorageUsage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	req, err := storageUsageRequest(r)
	if err != nil {
		writeAPIError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, _ := domain.CallerFromContext(ctx)
	// The right that the cleanup of web bundles needs too.
	_, admin := globalRequest(r, policy.CapPolicyAdmin)
	viewer := storageusage.Viewer{
		ID:           caller.AuthMethod + ":" + caller.Subject,
		ServiceAdmin: admin,
		ReadsRepo:    func(name string) bool { return authorize(ctx, "repo:read", name, "") },
		ReadsApp: func(app storageusage.App) bool {
			ok, _ := mayListBuilds(ctx, app.ProjectID, app.ID, "")
			return ok
		},
	}
	// As the API of app state does, which only a person can use. Another credential
	// can have the same subject.
	if caller.IsHuman() {
		viewer.AppStateUser = caller.Subject
	}
	usage, err := backend.FromContext(ctx).StorageUsage().Report(ctx, viewer, req)
	switch {
	case errors.Is(err, storageusage.ErrInvalid):
		writeAPIError(w, r, http.StatusBadRequest, "invalid_request", strings.TrimPrefix(err.Error(), storageusage.ErrInvalid.Error()+": "))
	case err != nil:
		log.FromContext(ctx).Error("failed to report storage usage", "err", err)
		writeAPIError(w, r, http.StatusInternalServerError, "internal", "internal error")
	default:
		writeProto(w, r, http.StatusOK, usage)
	}
}
