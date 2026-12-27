package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// actorHeader names who a service acts for, for the audit trail only.
	actorHeader = "X-WorkFort-Actor"
	// maxOnBehalfOf bounds the on_behalf_of audit value, in runes.
	maxOnBehalfOf = 128
	// maxForgePRBody bounds the JSON body of pull request and issue writes.
	maxForgePRBody = 1 << 20
)

// registerForgePRRoutes registers the pull request routes of a repository's
// upstream forge. They must come before the catch-all /repos/{repo} routes.
func registerForgePRRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/upstream/prs", handleForgePRList).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream/prs/{number:[0-9]+}", handleForgePRGet).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream/prs/{number:[0-9]+}", handleForgePRUpdate).Methods("PATCH")
	r.HandleFunc("/repos/{repo:.+}/upstream/prs/{number:[0-9]+}/diff", handleForgePRDiff).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream/prs/{number:[0-9]+}/review", handleForgePRReview).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/upstream/prs/{number:[0-9]+}/merge", handleForgePRMerge).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/upstream/prs/{number:[0-9]+}/close", handleForgePRClose).Methods("POST")
}

func writePRError(w http.ResponseWriter, status int, code string, err error, extra ...any) {
	body := map[string]any{"code": code, "error": err.Error()}
	for i := 0; i+1 < len(extra); i += 2 {
		body[extra[i].(string)] = extra[i+1]
	}
	writeJSON(w, status, body)
}

// writeForgePRError maps pull request errors to statuses and codes. Missing
// token permissions are 424 Failed Dependency and name the permission.
func writeForgePRError(w http.ResponseWriter, r *http.Request, err error) {
	var mismatch *domain.ForgePRHeadMismatchError
	var merged *domain.ForgePRAlreadyMergedError
	switch {
	case errors.Is(err, domain.ErrMergeCeiling):
		writeMergeCeilingError(w, err)
	case errors.Is(err, domain.ErrProjectLeadsUnavailable):
		writeLeadsUnavailable(w, err)
	case errors.Is(err, backend.ErrForgePRForbidden):
		writePRError(w, http.StatusForbidden, "forbidden", err)
	case errors.As(err, &mismatch):
		writePRError(w, http.StatusConflict, "head_sha_mismatch", err, "head_sha", mismatch.Actual)
	case errors.Is(err, domain.ErrForgePRHeadMismatch):
		writePRError(w, http.StatusConflict, "head_sha_mismatch", err)
	case errors.As(err, &merged):
		writePRError(w, http.StatusConflict, "already_merged", err, "merge_sha", merged.MergeSHA)
	case errors.Is(err, domain.ErrForgePRAlreadyMerged):
		writePRError(w, http.StatusConflict, "already_merged", err)
	case errors.Is(err, domain.ErrForgePRNotMergeable):
		writePRError(w, http.StatusConflict, "not_mergeable", err)
	case errors.Is(err, domain.ErrForgePRMergeMethodNotAllowed):
		writePRError(w, http.StatusBadRequest, "merge_method_not_allowed", err)
	case errors.Is(err, domain.ErrInvalidForgePRRequest):
		writePRError(w, http.StatusBadRequest, "invalid_request", err)
	default:
		writeForgeCallError(w, r, err, "forge pull request request failed")
	}
}

// writeForgeCallError maps the errors that pull request and issue requests share.
// generic is what the client gets to know about any other error.
func writeForgeCallError(w http.ResponseWriter, r *http.Request, err error, generic string) {
	var limited *domain.ForgeRateLimitError
	switch {
	case errors.Is(err, backend.ErrUpstreamValidation):
		writePRError(w, http.StatusBadRequest, "invalid_request", err)
	case errors.Is(err, domain.ErrRepoNotFound):
		writePRError(w, http.StatusNotFound, "not_found", err)
	case errors.Is(err, domain.ErrForgeAccessDenied), errors.Is(err, domain.ErrForgeTokenUnavailable):
		writePRError(w, http.StatusFailedDependency, "forge_access_denied", err)
	case errors.Is(err, domain.ErrForgeNotFound), errors.Is(err, domain.ErrForgeRepoNotFound):
		writePRError(w, http.StatusNotFound, "not_found", err)
	case errors.As(err, &limited):
		writePRError(w, http.StatusServiceUnavailable, "rate_limited", err)
	case errors.Is(err, domain.ErrUnsupported):
		writePRError(w, http.StatusNotImplemented, "unsupported", err)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writePRError(w, http.StatusGatewayTimeout, "timeout", err)
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "forge_error", "error": forgeFailure(r, generic, err)})
	}
}

// forgePRTarget reads the repository and pull request number of a request
// and checks pr:read on the repository, which every route needs before the
// forge is called.
func forgePRTarget(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	vars := mux.Vars(r)
	name := vars["repo"]
	if !authorize(r.Context(), "pr:read", name, "") {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "forbidden"})
		return "", 0, false
	}
	number := 0
	if raw, ok := vars["number"]; ok {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "invalid pull request number"})
			return "", 0, false
		}
		number = n
	}
	return name, number, true
}

// decodePRBody decodes an optional body into m.
func decodePRBody(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxForgePRBody))
	if err == nil && len(bytes.TrimSpace(body)) > 0 {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "invalid JSON body: " + err.Error()})
		return false
	}
	return true
}

// cleanOnBehalfOf trims an audit-only actor name, drops control characters
// and bounds its length.
func cleanOnBehalfOf(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if rs := []rune(s); len(rs) > maxOnBehalfOf {
		s = string(rs[:maxOnBehalfOf])
	}
	return s
}

// prActor is the authenticated caller, plus who it acts for from the body's
// on_behalf_of or else the X-WorkFort-Actor header. That is audit-only.
func prActor(r *http.Request, onBehalfOf string) backend.ForgePRActor {
	ctx := r.Context()
	var a backend.ForgePRActor
	if id, ok := domain.CallerFromContext(ctx); ok {
		a.ActorID, a.ActorName = id.Subject, id.CanonicalName()
	} else if id := domain.IdentityFromContext(ctx); id != nil {
		a.ActorID, a.ActorName = id.ID, id.Username
	}
	a.OnBehalfOf = cleanOnBehalfOf(onBehalfOf)
	if a.OnBehalfOf == "" {
		a.OnBehalfOf = cleanOnBehalfOf(r.Header.Get(actorHeader))
	}
	return a
}

// prAuthorizer checks capabilities of the caller on branches of name.
func prAuthorizer(r *http.Request, name string) backend.ForgePRAuthorizer {
	ctx := r.Context()
	return func(capability, branch string) (bool, error) { return decide(ctx, capability, name, branch) }
}

func handleForgePRList(w http.ResponseWriter, r *http.Request) {
	name, _, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	res, err := backend.FromContext(r.Context()).ForgePullRequests(r.Context(), name, r.URL.Query().Get("state"))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamPRListToProto(res))
}

func handleForgePRGet(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	pr, err := backend.FromContext(r.Context()).ForgePullRequest(r.Context(), name, number)
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamPRToProto(*pr))
}

func handleForgePRDiff(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	lim, ok := diffLimitsFromQuery(w, r)
	if !ok {
		return
	}
	diff, err := backend.FromContext(r.Context()).ForgePullRequestDiff(r.Context(), name, number, lim)
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writePlain(w, r, http.StatusOK, diffToProto(diff))
}

func handleForgePRUpdate(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	var req combinev1.PatchUpstreamPullRequestRequest
	if !decodePRBody(w, r, &req) {
		return
	}
	pr, err := backend.FromContext(r.Context()).UpdateForgePullRequest(r.Context(), name, number,
		backend.ForgePRUpdateInput{Base: req.Base, Title: req.Title, Body: req.Body},
		prActor(r, req.OnBehalfOf), prAuthorizer(r, name))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamPRToProto(*pr))
}

func handleForgePRReview(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	var req combinev1.ReviewUpstreamPullRequestRequest
	if !decodePRBody(w, r, &req) {
		return
	}
	res, err := backend.FromContext(r.Context()).ReviewForgePullRequest(r.Context(), name, number,
		backend.ForgePRReviewInput{Event: req.Event, Body: req.Body, HeadSHA: req.HeadSha},
		prActor(r, req.OnBehalfOf), prAuthorizer(r, name))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamReviewToProto(res))
}

func handleForgePRMerge(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	var req combinev1.MergeUpstreamPullRequestRequest
	if !decodePRBody(w, r, &req) {
		return
	}
	res, err := backend.FromContext(r.Context()).MergeForgePullRequest(r.Context(), name, number,
		backend.ForgePRMergeInput{
			HeadSHA: req.HeadSha, MergeMethod: domain.MergeMethod(req.MergeMethod),
			CommitTitle: req.CommitTitle, CommitMessage: req.CommitMessage, DeleteBranch: req.DeleteBranch,
		},
		prActor(r, req.OnBehalfOf), prAuthorizer(r, name))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamMergeToProto(res))
}

func handleForgePRClose(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	var req combinev1.CloseUpstreamPullRequestRequest
	if !decodePRBody(w, r, &req) {
		return
	}
	pr, err := backend.FromContext(r.Context()).CloseForgePullRequest(r.Context(), name, number,
		backend.ForgePRCloseInput{Comment: req.Comment}, prActor(r, req.OnBehalfOf), prAuthorizer(r, name))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamPRToProto(*pr))
}
