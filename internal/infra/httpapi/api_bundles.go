package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/appaccess"
	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/bundles"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

const (
	// maxBundleIndexBody fits an index of the most files with the longest paths.
	maxBundleIndexBody = 4 << 20
	maxPromoteBody     = 16 << 10
	// bundleReadTimeout ends an upload whose client stopped sending.
	bundleReadTimeout = time.Minute
)

// RegisterBundleRoutes registers the API for uploading, reading, promoting and
// cleaning up web bundles.
func RegisterBundleRoutes(r *mux.Router) {
	r.HandleFunc("/bundles/uploads", handleBeginBundleUpload).Methods("POST")
	r.HandleFunc("/bundles/uploads/{upload}/files/{sha256}", handleUploadBundleFile).Methods("PUT")
	r.HandleFunc("/bundles/uploads/{upload}/complete", handleCompleteBundleUpload).Methods("POST")
	r.HandleFunc("/bundles/promotions", handlePromoteBundle).Methods("POST")
	r.HandleFunc("/bundles/promotions/{project}/{app}/{channel}", handleGetBundlePromotion).Methods("GET")
	r.HandleFunc("/bundles/visibility", handleSetBundleVisibility).Methods("POST")
	r.HandleFunc("/bundles/visibility/{project}/{app}/{channel}", handleGetBundleVisibility).Methods("GET")
	r.HandleFunc("/bundles/manifests/{project}/{app}/{digest}", handleGetBundleManifest).Methods("GET", "HEAD")
	r.HandleFunc("/bundles/files/{project}/{app}/{digest}/{path:.*}", handleGetBundleFile).Methods("GET", "HEAD")
	r.HandleFunc("/bundles/covers/{project}/{app}/{digest}", handleGetBundleCover).Methods("GET", "HEAD")
	r.HandleFunc("/bundles/builds/{project}/{app}", handleListBundleBuilds).Methods("GET")
	r.HandleFunc("/bundles/promoted", handleListPromotedBundles).Methods("POST")
	r.HandleFunc("/bundles/cleanup", handleBundleCleanup).Methods("GET", "POST")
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
	bundles.CodeNoReceipt:      http.StatusUnprocessableEntity,
	bundles.CodeStaleRevision:  http.StatusConflict,
	bundles.CodeTestChannel:    http.StatusConflict,
	bundles.CodeNotPromoted:    http.StatusNotFound,
	bundles.CodeNotFound:       http.StatusNotFound,
}

func writeProto(w http.ResponseWriter, r *http.Request, status int, m proto.Message) {
	body, err := marshalAnswer(m)
	if err != nil {
		writeEncodeError(w, r, err)
		return
	}
	writeJSONBody(w, status, body)
}

func writeEncodeError(w http.ResponseWriter, r *http.Request, err error) {
	log.FromContext(r.Context()).Error("failed to encode response", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

func writeJSONBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeBundleError(w http.ResponseWriter, r *http.Request, err error) {
	var refused *bundles.Error
	if errors.As(err, &refused) {
		writeProto(w, r, bundleErrorStatus[refused.Code], &combinev1.WebBundleError{
			Code: refused.Code, Message: refused.Message, ExistingReceipt: refused.Receipt, CurrentPromotion: refused.Current,
		})
		return
	}
	log.FromContext(r.Context()).Error("web bundle request failed", "err", err)
	writeProto(w, r, http.StatusInternalServerError, &combinev1.WebBundleError{Code: "internal", Message: "internal error"})
}

// checkBundlePolicy requires capability for an app. Unlike checkPolicy, it
// denies when no policy is active.
func checkBundlePolicy(w http.ResponseWriter, r *http.Request, capability, projectID, appID string) bool {
	if !mayBundle(r.Context(), capability, projectID, appID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	return true
}

func mayBundle(ctx context.Context, capability, projectID, appID string) bool {
	return policy.ActiveFromContext(ctx) != nil && authorizeBy(ctx, capability, func(pol *policy.Policy, c policy.Caller) bool {
		return pol.Allows(c, capability, policy.BundleTarget(projectID, appID), "")
	})
}

// authorizeChannelRead checks the channel in the URL and that the caller may see
// it and what is live on it: whoever promotes the app, people who may see the
// channel, and a service with bundle:read that reads for such a person (named
// in the user header; it then also needs bundle:act-for-user). If only that
// person may not see it, the answer is the same 404 as for an unknown build, as
// on the file routes; 403 stays for a service that lacks a right. member is set
// if the person is in the team that owns the project.
func authorizeChannelRead(w http.ResponseWriter, r *http.Request) (channel domain.WebBundleChannel, member, ok bool) {
	ctx, vars := r.Context(), mux.Vars(r)
	channel = domain.WebBundleChannel{ProjectID: vars["project"], AppID: vars["app"], Channel: vars["channel"]}
	if err := bundles.CheckChannel(channel); err != nil {
		writeBundleError(w, r, err)
		return channel, false, false
	}
	subject := r.Header.Values(userSubjectHeader)
	if len(subject) > 1 {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: userSubjectHeader + " must name the user once"})
		return channel, false, false
	}
	onBehalfOf := strings.Join(subject, "")

	// Refused before looking, so that "not promoted" is only ever told to those
	// who may know it.
	promoter := mayBundle(ctx, policy.CapBundlePromote, channel.ProjectID, channel.AppID)
	caller, signedIn := auth.IdentityFromContext(ctx)
	access := appaccess.FromContext(ctx)
	var user domain.AppUser
	err := domain.ErrNoUser
	if signedIn && (onBehalfOf == "" || mayBundle(ctx, policy.CapBundleRead, channel.ProjectID, channel.AppID)) {
		user, err = access.User(ctx, caller, onBehalfOf)
	}
	if err != nil {
		if !promoter {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		}
		return channel, false, promoter
	}
	member = access.Projects(ctx, user).Has(channel.ProjectID)
	if promoter {
		return channel, member, true
	}
	ok, err = access.MaySee(ctx, user, channel)
	switch {
	case err != nil:
		writeBundleError(w, r, err)
	case !ok && onBehalfOf != "":
		writeBundleError(w, r, bundles.ErrNotFound)
	case !ok:
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
	}
	return channel, member, ok && err == nil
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
	owner := domain.Principal{Kind: req.GetOwner().GetKind(), ID: req.GetOwner().GetId()}
	if req.GetOwner() == nil {
		if !checkBundlePolicy(w, r, policy.CapBundleUpload, projectID, appID) {
			return
		}
	} else if !mayUploadForOwner(r.Context(), owner, projectID, appID) {
		// One answer for every reason, so that it doesn't tell which owners
		// exist or may upload.
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	caller, _ := auth.IdentityFromContext(r.Context())
	resp, err := backend.FromContext(r.Context()).Bundles().Begin(r.Context(), caller.Subject, &req)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	logBundleUpload(r.Context(), "web bundle upload began",
		domain.WebBundleJob{ProjectID: projectID, AppID: appID, JobID: req.GetJobId()},
		domain.WebBundleUploader{Caller: caller.Subject, Owner: owner})
	writeProto(w, r, http.StatusOK, resp)
}

// mayUploadForOwner reports whether the caller may name an owner, and owner may
// upload to the app.
func mayUploadForOwner(ctx context.Context, owner domain.Principal, projectID, appID string) bool {
	pol := policy.ActiveFromContext(ctx)
	if pol == nil || !authorize(ctx, policy.CapBundleUploadForOwner, "", "") {
		return false
	}
	return pol.AllowsOwner(owner, policy.CapBundleUpload, policy.BundleTarget(projectID, appID))
}

// bundleUpload is an upload that the caller may continue.
type bundleUpload struct {
	svc *bundles.Service
	id  string
	job domain.WebBundleJob
	by  domain.WebBundleUploader
}

// authorizeBundleUpload requires that the caller began the upload and that its
// owner, or without one the caller, may still upload to the app.
func authorizeBundleUpload(w http.ResponseWriter, r *http.Request) (*bundleUpload, bool) {
	forbidden := func() (*bundleUpload, bool) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return nil, false
	}
	caller, ok := auth.IdentityFromContext(r.Context())
	if !ok {
		return forbidden()
	}
	u := &bundleUpload{svc: backend.FromContext(r.Context()).Bundles(), id: mux.Vars(r)["upload"]}
	var err error
	if u.job, u.by, err = u.svc.Target(r.Context(), u.id); err != nil {
		writeBundleError(w, r, err)
		return nil, false
	}
	// Uploads from before the caller was recorded have none.
	if u.by.Caller == "" || u.by.Caller != caller.Subject {
		return forbidden()
	}
	if u.by.Owner == (domain.Principal{}) {
		return u, checkBundlePolicy(w, r, policy.CapBundleUpload, u.job.ProjectID, u.job.AppID)
	}
	if !mayUploadForOwner(r.Context(), u.by.Owner, u.job.ProjectID, u.job.AppID) {
		return forbidden()
	}
	return u, true
}

// logBundleUpload logs a step of an upload with who makes it and for whom.
func logBundleUpload(ctx context.Context, msg string, job domain.WebBundleJob, by domain.WebBundleUploader) {
	// The log library reserves the key "caller".
	fields := []any{"principal", by.Caller, "project", job.ProjectID, "app", job.AppID, "job_id", job.JobID}
	if by.Owner != (domain.Principal{}) {
		fields = append(fields, "owner", by.Owner.Kind+":"+by.Owner.ID)
	}
	log.FromContext(ctx).Info(msg, fields...)
}

func handleUploadBundleFile(w http.ResponseWriter, r *http.Request) {
	u, ok := authorizeBundleUpload(w, r)
	if !ok {
		return
	}
	rc := http.NewResponseController(w)
	resp, err := u.svc.StoreFile(r.Context(), u.id, mux.Vars(r)["sha256"], r.ContentLength, &steadyReader{r: r.Body, rc: rc})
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
	u, ok := authorizeBundleUpload(w, r)
	if !ok {
		return
	}
	receipt, err := u.svc.Complete(r.Context(), u.id)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	logBundleUpload(r.Context(), "web bundle upload completed", u.job, u.by)
	writeProto(w, r, http.StatusOK, &combinev1.CompleteWebBundleUploadResponse{Receipt: receipt})
}

func handlePromoteBundle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPromoteBody))
	var req combinev1.PromoteWebBundleRequest
	if err == nil {
		err = wire.Unmarshal(body, &req)
	}
	if err != nil {
		writeBundleError(w, r, &bundles.Error{Code: bundles.CodeInvalidRequest, Message: "the body must be a PromoteWebBundleRequest"})
		return
	}
	target := req.GetTarget()
	channel, err := bundles.CheckRelease(target)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	if !checkBundlePolicy(w, r, policy.CapBundlePromote, channel.ProjectID, channel.AppID) {
		return
	}
	caller, _ := auth.IdentityFromContext(r.Context())
	promotion, err := backend.FromContext(r.Context()).Bundles().Promote(r.Context(), target, caller.Subject)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, &combinev1.PromoteWebBundleResponse{Promotion: promotion})
}

func handleGetBundlePromotion(w http.ResponseWriter, r *http.Request) {
	channel, _, ok := authorizeChannelRead(w, r)
	if !ok {
		return
	}
	promotion, err := backend.FromContext(r.Context()).Bundles().Promotion(r.Context(), channel)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, promotion)
}
