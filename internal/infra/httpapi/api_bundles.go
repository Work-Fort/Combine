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

	"github.com/Work-Fort/Combine/internal/app/arcade"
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

// RegisterBundleRoutes registers the API for uploading and promoting private web
// bundles.
func RegisterBundleRoutes(r *mux.Router) {
	r.HandleFunc("/bundles/uploads", handleBeginBundleUpload).Methods("POST")
	r.HandleFunc("/bundles/uploads/{upload}/files/{sha256}", handleUploadBundleFile).Methods("PUT")
	r.HandleFunc("/bundles/uploads/{upload}/complete", handleCompleteBundleUpload).Methods("POST")
	r.HandleFunc("/bundles/promotions", handlePromoteBundle).Methods("POST")
	r.HandleFunc("/bundles/promotions/{project}/{game}/{channel}", handleGetBundlePromotion).Methods("GET")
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
	bundles.CodeNotPromoted:    http.StatusNotFound,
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
		writeProto(w, r, bundleErrorStatus[refused.Code], &combinev1.WebBundleError{
			Code: refused.Code, Message: refused.Message, ExistingReceipt: refused.Receipt, CurrentPromotion: refused.Current,
		})
		return
	}
	log.FromContext(r.Context()).Error("web bundle request failed", "err", err)
	writeProto(w, r, http.StatusInternalServerError, &combinev1.WebBundleError{Code: "internal", Message: "internal error"})
}

// checkBundlePolicy requires capability for a game. Unlike checkPolicy, it
// denies when no policy is active.
func checkBundlePolicy(w http.ResponseWriter, r *http.Request, capability, projectID, gameID string) bool {
	if !mayBundle(r.Context(), capability, projectID, gameID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return false
	}
	return true
}

func mayBundle(ctx context.Context, capability, projectID, gameID string) bool {
	return policy.ActiveFromContext(ctx) != nil && authorize(ctx, capability, policy.BundleTarget(projectID, gameID), "")
}

// mayReadPromotion reports whether the caller may see what is live on the
// channels of a game: people who may open the game, and whoever promotes it.
func mayReadPromotion(ctx context.Context, projectID, gameID string) bool {
	if mayBundle(ctx, policy.CapBundlePromote, projectID, gameID) {
		return true
	}
	caller, ok := auth.IdentityFromContext(ctx)
	if !ok {
		return false
	}
	games := arcade.FromContext(ctx)
	player, err := games.Player(ctx, caller, "")
	return err == nil && games.MayOpen(ctx, player, domain.GameBuild{ProjectID: projectID, GameID: gameID})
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
	if err := bundles.CheckTarget(&req); err != nil {
		writeBundleError(w, r, err)
		return
	}
	if !checkBundlePolicy(w, r, policy.CapBundleUpload, req.GetProjectId(), req.GetGameId()) {
		return
	}
	resp, err := backend.FromContext(r.Context()).Bundles().Begin(r.Context(), &req)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, resp)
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
	if err := bundles.CheckRelease(target); err != nil {
		writeBundleError(w, r, err)
		return
	}
	if !checkBundlePolicy(w, r, policy.CapBundlePromote, target.GetProjectId(), target.GetGameId()) {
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
	vars := mux.Vars(r)
	channel := domain.WebBundleChannel{ProjectID: vars["project"], GameID: vars["game"], Channel: vars["channel"]}
	if err := bundles.CheckChannel(channel); err != nil {
		writeBundleError(w, r, err)
		return
	}
	// Refused before looking, so that "not promoted" is only ever told to those
	// who may know it.
	if !mayReadPromotion(r.Context(), channel.ProjectID, channel.GameID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	promotion, err := backend.FromContext(r.Context()).Bundles().Promotion(r.Context(), channel)
	if err != nil {
		writeBundleError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, promotion)
}
