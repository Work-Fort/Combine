package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/github"
)

const (
	// actorHeader names who a service acts for, for the audit trail only.
	actorHeader = "X-WorkFort-Actor"
	// maxOnBehalfOf bounds the on_behalf_of audit value, in runes.
	maxOnBehalfOf = 128
	// maxForgePRBody bounds the JSON body of pull request writes.
	maxForgePRBody = 1 << 20
)

// registerForgePRRoutes registers the pull request routes of a repository's
// upstream forge. They must come before the catch-all /repos/{repo} routes.
func registerForgePRRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/upstream/prs", handleForgePRList).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream/prs/{number:[0-9]+}", handleForgePRGet).Methods("GET")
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
	var limited *github.RateLimitError
	var mismatch *domain.ForgePRHeadMismatchError
	var merged *domain.ForgePRAlreadyMergedError
	switch {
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
	case errors.Is(err, domain.ErrInvalidForgePRRequest), errors.Is(err, backend.ErrUpstreamValidation):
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
		log.FromContext(r.Context()).Error("forge pull request request failed", "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "forge_error", "error": "forge pull request request failed"})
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

// decodePRBody decodes an optional JSON body into v.
func decodePRBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxForgePRBody))
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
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
	if id, ok := auth.IdentityFromContext(ctx); ok {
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
	return func(capability, branch string) bool { return authorize(ctx, capability, name, branch) }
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
	writeJSON(w, http.StatusOK, res)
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
	writeJSON(w, http.StatusOK, pr)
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
	writeJSON(w, http.StatusOK, diff)
}

func handleForgePRReview(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Event      string `json:"event"`
		Body       string `json:"body"`
		HeadSHA    string `json:"head_sha"`
		OnBehalfOf string `json:"on_behalf_of"`
	}
	if !decodePRBody(w, r, &req) {
		return
	}
	res, err := backend.FromContext(r.Context()).ReviewForgePullRequest(r.Context(), name, number,
		backend.ForgePRReviewInput{Event: req.Event, Body: req.Body, HeadSHA: req.HeadSHA},
		prActor(r, req.OnBehalfOf), prAuthorizer(r, name))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func handleForgePRMerge(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		HeadSHA       string `json:"head_sha"`
		MergeMethod   string `json:"merge_method"`
		CommitTitle   string `json:"commit_title"`
		CommitMessage string `json:"commit_message"`
		DeleteBranch  bool   `json:"delete_branch"`
		OnBehalfOf    string `json:"on_behalf_of"`
	}
	if !decodePRBody(w, r, &req) {
		return
	}
	res, err := backend.FromContext(r.Context()).MergeForgePullRequest(r.Context(), name, number,
		backend.ForgePRMergeInput{
			HeadSHA: req.HeadSHA, MergeMethod: domain.MergeMethod(req.MergeMethod),
			CommitTitle: req.CommitTitle, CommitMessage: req.CommitMessage, DeleteBranch: req.DeleteBranch,
		},
		prActor(r, req.OnBehalfOf), prAuthorizer(r, name))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func handleForgePRClose(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgePRTarget(w, r)
	if !ok {
		return
	}
	var req struct {
		Comment    string `json:"comment"`
		OnBehalfOf string `json:"on_behalf_of"`
	}
	if !decodePRBody(w, r, &req) {
		return
	}
	pr, err := backend.FromContext(r.Context()).CloseForgePullRequest(r.Context(), name, number,
		backend.ForgePRCloseInput{Comment: req.Comment}, prActor(r, req.OnBehalfOf), prAuthorizer(r, name))
	if err != nil {
		writeForgePRError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}
