package web

import (
	"errors"
	"net/http"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
)

// registerForgeIssueRoutes registers the issue routes of a repository's
// upstream forge. They must come before the routes of Combine's own issues,
// which would take them for issues of a repository named ".../upstream".
func registerForgeIssueRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/upstream/issues", handleForgeIssueList).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream/issues/{number:[0-9]+}", handleForgeIssueGet).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream/issues/{number:[0-9]+}/comments", handleForgeIssueComment).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/upstream/issues/{number:[0-9]+}/close", handleForgeIssueClose).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/upstream/issues/{number:[0-9]+}/reopen", handleForgeIssueReopen).Methods("POST")
}

// writeForgeIssueError maps issue errors to statuses and codes, those that all
// forge requests share as for pull requests.
func writeForgeIssueError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidForgeIssueRequest):
		writePRError(w, http.StatusBadRequest, "invalid_request", err)
	case errors.Is(err, domain.ErrForgeIssueNotFound):
		writePRError(w, http.StatusNotFound, "not_found", err)
	default:
		writeForgeCallError(w, r, err, "forge issue request failed")
	}
}

// forgeIssueTarget checks capability on the repository of a request and reads
// its issue number, if the route has one.
func forgeIssueTarget(w http.ResponseWriter, r *http.Request, capability string) (string, int, bool) {
	vars := mux.Vars(r)
	name := vars["repo"]
	if !authorize(r.Context(), capability, name, "") {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "forbidden"})
		return "", 0, false
	}
	raw, ok := vars["number"]
	if !ok {
		return name, 0, true
	}
	number, err := strconv.Atoi(raw)
	if err != nil || number <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "invalid issue number"})
		return "", 0, false
	}
	return name, number, true
}

func handleForgeIssueList(w http.ResponseWriter, r *http.Request) {
	name, _, ok := forgeIssueTarget(w, r, "issue:read")
	if !ok {
		return
	}
	q := r.URL.Query()
	in := backend.ForgeIssueListInput{State: q.Get("state"), Cursor: q.Get("cursor")}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "limit must be a positive number"})
			return
		}
		in.Limit = n
	}
	list, err := backend.FromContext(r.Context()).ListForgeIssues(r.Context(), name, in)
	if err != nil {
		writeForgeIssueError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamIssueListToProto(list))
}

func handleForgeIssueGet(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgeIssueTarget(w, r, "issue:read")
	if !ok {
		return
	}
	issue, err := backend.FromContext(r.Context()).GetForgeIssue(r.Context(), name, number)
	if err != nil {
		writeForgeIssueError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamIssueToProto(*issue))
}

// handleForgeIssueComment takes who the caller acts for from the
// X-WorkFort-Actor header only: the body has no on_behalf_of.
func handleForgeIssueComment(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgeIssueTarget(w, r, "issue:write")
	if !ok {
		return
	}
	var req combinev1.CommentUpstreamIssueRequest
	if !decodePRBody(w, r, &req) {
		return
	}
	comment, err := backend.FromContext(r.Context()).CommentForgeIssue(r.Context(), name, number, req.Body, prActor(r, ""))
	if err != nil {
		writeForgeIssueError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusCreated, upstreamIssueCommentToProto(*comment))
}

func handleForgeIssueClose(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgeIssueTarget(w, r, "issue:write")
	if !ok {
		return
	}
	var req combinev1.CloseUpstreamIssueRequest
	if !decodePRBody(w, r, &req) {
		return
	}
	issue, err := backend.FromContext(r.Context()).CloseForgeIssue(r.Context(), name, number,
		backend.ForgeIssueCloseInput{Comment: req.Comment, Reason: req.Reason}, prActor(r, req.OnBehalfOf))
	if err != nil {
		writeForgeIssueError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamIssueToProto(*issue))
}

func handleForgeIssueReopen(w http.ResponseWriter, r *http.Request) {
	name, number, ok := forgeIssueTarget(w, r, "issue:write")
	if !ok {
		return
	}
	var req combinev1.ReopenUpstreamIssueRequest
	if !decodePRBody(w, r, &req) {
		return
	}
	issue, err := backend.FromContext(r.Context()).ReopenForgeIssue(r.Context(), name, number, req.Comment, prActor(r, req.OnBehalfOf))
	if err != nil {
		writeForgeIssueError(w, r, err)
		return
	}
	writeProto(w, r, http.StatusOK, upstreamIssueToProto(*issue))
}
