package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const (
	// maxBundleIndexBody fits an index of the most files with the longest paths.
	maxBundleIndexBody = 4 << 20
	// bundleReadTimeout ends an upload whose client stopped sending.
	bundleReadTimeout = time.Minute
)

// RegisterBundleRoutes registers the API for uploading and reading private web
// bundles.
func RegisterBundleRoutes(r *mux.Router) {
	r.HandleFunc("/bundles/uploads", handleBeginBundleUpload).Methods("POST")
	r.HandleFunc("/bundles/uploads/{upload}/files/{sha256}", handleUploadBundleFile).Methods("PUT")
	r.HandleFunc("/bundles/uploads/{upload}/complete", handleCompleteBundleUpload).Methods("POST")
	r.HandleFunc("/bundles/manifests/{project}/{app}/{digest}", handleGetBundleManifest).Methods("GET", "HEAD")
	r.HandleFunc("/bundles/files/{project}/{app}/{digest}/{path:.*}", handleGetBundleFile).Methods("GET", "HEAD")
}

var bundleErrorStatus = map[string]int{
	bundles.CodeInvalidRequest: http.StatusBadRequest,
	bundles.CodeInvalidBundle:  http.StatusUnprocessableEntity,
	bundles.CodeInvalidCover:   http.StatusUnprocessableEntity,
	bundles.CodeTooLarge:       http.StatusRequestEntityTooLarge,
	bundles.CodeOverBudget:     http.StatusInsufficientStorage,
	bundles.CodeHashMismatch:   http.StatusUnprocessableEntity,
	bundles.CodeMissingFiles:   http.StatusConflict,
	bundles.CodeJobConflict:    http.StatusConflict,
	bundles.CodeUploadNotFound: http.StatusNotFound,
	bundles.CodeUnknownFile:    http.StatusNotFound,
	bundles.CodeNotFound:       http.StatusNotFound,
}

func writeProto(w http.ResponseWriter, r *http.Request, status int, m proto.Message) {
	body, err := wire.Marshal(m)
	if err != nil {
		log.FromContext(r.Context()).Error("failed to encode response", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeBundleError(w http.ResponseWriter, r *http.Request, err error) {
	var refused *bundles.Error
	if errors.As(err, &refused) {
		writeProto(w, r, bundleErrorStatus[refused.Code], &combinev1.WebBundleError{Code: refused.Code, Message: refused.Message})
		return
	}
	log.FromContext(r.Context()).Error("web bundle request failed", "err", err)
	writeProto(w, r, http.StatusInternalServerError, &combinev1.WebBundleError{Code: "internal", Message: "internal error"})
}

// checkBundlePolicy requires capability for an app. Unlike checkPolicy, it
// denies when no policy is active.
func checkBundlePolicy(w http.ResponseWriter, r *http.Request, capability, projectID, appID string) bool {
	if policy.ActiveFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	return checkPolicy(w, r, capability, policy.BundleTarget(projectID, appID), "")
}

func handleBeginBundleUpload(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBundleIndexBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeTooLarge, Message: "the file index is too large"})
		return
	}
	var req combinev1.BeginWebBundleUploadRequest
	if err == nil {
		err = wire.Unmarshal(body, &req)
	}
	if err != nil {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: "the body must be a BeginWebBundleUploadRequest"})
		return
	}
	projectID, appID, err := bundles.CheckTarget(&req)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	if req.GetOwner() == nil {
		if !checkBundlePolicy(w, r, policy.CapBundleUpload, projectID, appID) {
			return
		}
	} else if !mayUploadForOwner(r.Context(), req.GetOwner(), projectID, appID) {
		// One answer for every reason, so that it doesn't tell which owners
		// exist or may upload.
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	resp, err := backend.FromContext(r.Context()).Bundles().Begin(r.Context(), &req)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	caller, _ := auth.IdentityFromContext(r.Context())
	fields := []any{"principal", caller.Subject, "project", projectID, "app", appID, "job_id", req.GetJobId()}
	if o := req.GetOwner(); o != nil {
		fields = append(fields, "owner", o.GetKind()+":"+o.GetId())
	}
	log.FromContext(r.Context()).Info("web bundle upload began", fields...)
	writeProto(w, r, http.StatusOK, resp)
}

// mayUploadForOwner reports whether the caller may name an owner, and owner may
// upload to the app.
func mayUploadForOwner(ctx context.Context, o *combinev1.UploadOwner, projectID, appID string) bool {
	pol := policy.ActiveFromContext(ctx)
	if pol == nil || !authorize(ctx, policy.CapBundleUploadForOwner, "", "") {
		return false
	}
	owner := domain.Principal{Kind: o.GetKind(), ID: o.GetId()}
	return pol.AllowsOwner(owner, policy.CapBundleUpload, policy.BundleTarget(projectID, appID))
}

// authorizeBundleUpload requires bundle:upload for the game of an upload.
func authorizeBundleUpload(w http.ResponseWriter, r *http.Request) (*bundles.Service, string, bool) {
	if _, ok := auth.IdentityFromContext(r.Context()); !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return nil, "", false
	}
	svc, id := backend.FromContext(r.Context()).Bundles(), mux.Vars(r)["upload"]
	target, err := svc.Target(r.Context(), id)
	if err != nil {
		writeBundleError(w, r, err)
		return nil, "", false
	}
	return svc, id, checkBundlePolicy(w, r, policy.CapBundleUpload, target.ProjectID, target.GameID)
}

func handleUploadBundleFile(w http.ResponseWriter, r *http.Request) {
	svc, id, ok := authorizeBundleUpload(w, r)
	if !ok {
		return
	}
	rc := http.NewResponseController(w)
	resp, err := svc.StoreFile(r.Context(), id, mux.Vars(r)["sha256"], r.ContentLength, &steadyReader{r: r.Body, rc: rc})
	// Best effort, like setting it: the connection may serve more requests.
	_ = rc.SetReadDeadline(time.Time{})
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, resp)
}

// steadyReader fails once the client sends nothing for bundleReadTimeout,
// however long the whole body takes.
type steadyReader struct {
	r  io.Reader
	rc *http.ResponseController
}

func (s *steadyReader) Read(p []byte) (int, error) {
	_ = s.rc.SetReadDeadline(time.Now().Add(bundleReadTimeout))
	return s.r.Read(p)
}

func handleCompleteBundleUpload(w http.ResponseWriter, r *http.Request) {
	svc, id, ok := authorizeBundleUpload(w, r)
	if !ok {
		return
	}
	receipt, err := svc.Complete(r.Context(), id)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, &combinev1.CompleteWebBundleUploadResponse{Receipt: receipt})
}
