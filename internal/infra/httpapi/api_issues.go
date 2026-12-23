package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

type identityRef struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// RegisterIssueRoutes registers the issue REST API routes on the given router.
func RegisterIssueRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/issues", handleListIssues).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/issues", handleCreateIssue).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/issues/{number:[0-9]+}", handleGetIssue).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/issues/{number:[0-9]+}", handleUpdateIssue).Methods("PATCH")
	r.HandleFunc("/repos/{repo:.+}/issues/{number:[0-9]+}/comments", handleListComments).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/issues/{number:[0-9]+}/comments", handleCreateComment).Methods("POST")
}

func resolveIdentity(ctx context.Context, store domain.Store, id string) identityRef {
	ident, err := store.GetIdentityByID(ctx, id)
	if err != nil {
		return identityRef{ID: id}
	}
	return identityRef{ID: ident.ID, Username: ident.Username}
}

func issueToProto(ctx context.Context, store domain.Store, issue *domain.Issue) *combinev1.Issue {
	author := resolveIdentity(ctx, store, issue.AuthorID)
	resp := &combinev1.Issue{
		Number:     issue.Number,
		Title:      issue.Title,
		Body:       issue.Body,
		Status:     string(issue.Status),
		Resolution: string(issue.Resolution),
		Author:     author.proto(),
		Labels:     issue.Labels,
		CreatedAt:  protoTime(issue.CreatedAt),
		UpdatedAt:  protoTime(issue.UpdatedAt),
		ClosedAt:   protoTimePtr(issue.ClosedAt),
	}
	if issue.AssigneeID != nil {
		assignee := resolveIdentity(ctx, store, *issue.AssigneeID)
		resp.Assignee = assignee.proto()
	}
	return resp
}

func commentToProto(ctx context.Context, store domain.Store, c *domain.IssueComment) *combinev1.IssueComment {
	author := resolveIdentity(ctx, store, c.AuthorID)
	return &combinev1.IssueComment{
		Id: c.ID, Author: author.proto(), Body: c.Body, CreatedAt: protoTime(c.CreatedAt), UpdatedAt: protoTime(c.UpdatedAt),
	}
}

func handleCreateIssue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "issue:write", repoName, "") {
		return
	}

	var req combinev1.CreateIssueRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	if req.Title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title is required"})
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	issue := domain.Issue{
		RepoID:     repo.ID,
		AuthorID:   identity.ID,
		Title:      req.Title,
		Body:       req.Body,
		Status:     domain.IssueStatusOpen,
		AssigneeID: req.AssigneeId,
	}

	if err := store.CreateIssue(ctx, &issue); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create issue"})
		return
	}

	if len(req.Labels) > 0 {
		if err := store.SetIssueLabels(ctx, issue.ID, req.Labels); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to set labels"})
			return
		}
		issue.Labels = req.Labels
	}

	writeProto(w, r, http.StatusCreated, issueToProto(ctx, store, &issue))

	if wh, err := webhook.NewIssueOpenedEvent(ctx, identity, repo, &issue); err == nil {
		webhook.SendEvent(ctx, wh) //nolint:errcheck
	}
}

func handleGetIssue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "issue:read", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	issue, err := store.GetIssueByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "issue not found"})
		return
	}

	writeProto(w, r, http.StatusOK, issueToProto(ctx, store, issue))
}

func handleListIssues(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "issue:read", repoName, "") {
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	var opts domain.IssueListOptions
	if s := r.URL.Query().Get("status"); s != "" {
		status := domain.IssueStatus(s)
		opts.Status = &status
	}
	if l := r.URL.Query().Get("label"); l != "" {
		opts.Label = &l
	}
	if a := r.URL.Query().Get("assignee"); a != "" {
		opts.AssigneeID = &a
	}

	issues, err := store.ListIssues(ctx, repo.ID, opts)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list issues"})
		return
	}

	writeProtoList(w, r, http.StatusOK, protoList(issues, func(issue *domain.Issue) *combinev1.Issue {
		return issueToProto(ctx, store, issue)
	}))
}

// clearsLabels reports whether an UpdateIssueRequest body has an empty list of
// labels, which removes them all. The decoded message can't tell that from an
// absent list, which leaves them unchanged.
func clearsLabels(body []byte) bool {
	var sent struct {
		Labels []json.RawMessage `json:"labels"`
	}
	return json.Unmarshal(body, &sent) == nil && sent.Labels != nil && len(sent.Labels) == 0
}

func handleUpdateIssue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "issue:write", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	var req combinev1.UpdateIssueRequest
	body, ok := readWireBody(w, r, &req)
	if !ok {
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	issue, err := store.GetIssueByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "issue not found"})
		return
	}

	oldStatus := issue.Status

	if req.Title != nil {
		issue.Title = *req.Title
	}
	if req.Body != nil {
		issue.Body = *req.Body
	}
	if req.AssigneeId != nil {
		issue.AssigneeID = req.AssigneeId
	}
	if req.Status != nil {
		newStatus := domain.IssueStatus(*req.Status)
		if newStatus == domain.IssueStatusClosed && issue.Status != domain.IssueStatusClosed {
			now := time.Now()
			issue.ClosedAt = &now
		} else if newStatus != domain.IssueStatusClosed && issue.Status == domain.IssueStatusClosed {
			issue.ClosedAt = nil
		}
		issue.Status = newStatus
	}
	if req.Resolution != nil {
		issue.Resolution = domain.IssueResolution(*req.Resolution)
	}

	if err := store.UpdateIssue(ctx, issue); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update issue"})
		return
	}

	if len(req.Labels) > 0 || clearsLabels(body) {
		if err := store.SetIssueLabels(ctx, issue.ID, req.Labels); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to set labels"})
			return
		}
		issue.Labels = req.Labels
	}

	writeProto(w, r, http.StatusOK, issueToProto(ctx, store, issue))

	if req.Status != nil && domain.IssueStatus(*req.Status) != oldStatus {
		if wh, err := webhook.NewIssueStatusChangedEvent(ctx, identity, repo, issue, string(oldStatus), *req.Status); err == nil {
			webhook.SendEvent(ctx, wh) //nolint:errcheck
		}
		if issue.Status == domain.IssueStatusClosed {
			if wh, err := webhook.NewIssueClosedEvent(ctx, identity, repo, issue, string(issue.Resolution)); err == nil {
				webhook.SendEvent(ctx, wh) //nolint:errcheck
			}
		}
	}
}

func handleListComments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "issue:read", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	issue, err := store.GetIssueByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "issue not found"})
		return
	}

	comments, err := store.ListIssueComments(ctx, issue.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list comments"})
		return
	}

	writeProtoList(w, r, http.StatusOK, protoList(comments, func(c *domain.IssueComment) *combinev1.IssueComment {
		return commentToProto(ctx, store, c)
	}))
}

func handleCreateComment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "issue:write", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	var req combinev1.CreateCommentRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	if req.Body == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body is required"})
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	issue, err := store.GetIssueByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "issue not found"})
		return
	}

	comment := domain.IssueComment{
		IssueID:  issue.ID,
		AuthorID: identity.ID,
		Body:     req.Body,
	}

	if err := store.CreateIssueComment(ctx, &comment); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create comment"})
		return
	}

	writeProto(w, r, http.StatusCreated, commentToProto(ctx, store, &comment))

	if wh, err := webhook.NewIssueCommentEvent(ctx, identity, repo, issue, &comment); err == nil {
		webhook.SendEvent(ctx, wh) //nolint:errcheck
	}
}
