package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// RegisterPullRequestRoutes registers the pull request REST API routes.
func RegisterPullRequestRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/pulls", handleListPullRequests).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/pulls", handleCreatePullRequest).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}", handleGetPullRequest).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}", handleUpdatePullRequest).Methods("PATCH")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}/merge", handleMergePullRequest).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}/diff", handlePullRequestDiff).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}/commits", handlePullRequestCommits).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}/files", handlePullRequestFiles).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}/reviews", handleSubmitReview).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/pulls/{number:[0-9]+}/reviews", handleListReviews).Methods("GET")
}

func pullRequestToProto(ctx context.Context, store domain.Store, pr *domain.PullRequest) *combinev1.PullRequest {
	out := &combinev1.PullRequest{
		Number:       pr.Number,
		Title:        pr.Title,
		Body:         pr.Body,
		SourceBranch: pr.SourceBranch,
		TargetBranch: pr.TargetBranch,
		Status:       string(pr.Status),
		Author:       resolveIdentity(ctx, store, pr.AuthorID),
		CreatedAt:    protoTime(pr.CreatedAt),
		UpdatedAt:    protoTime(pr.UpdatedAt),
		MergedAt:     protoTimePtr(pr.MergedAt),
		ClosedAt:     protoTimePtr(pr.ClosedAt),
		BaseSha:      pr.BaseSHA,
		HeadSha:      pr.HeadSHA,
	}
	if pr.MergeMethod != nil {
		out.MergeMethod = proto.String(string(*pr.MergeMethod))
	}
	if pr.MergedBy != nil {
		out.MergedBy = resolveIdentity(ctx, store, *pr.MergedBy)
	}
	if pr.AssigneeID != nil {
		out.Assignee = resolveIdentity(ctx, store, *pr.AssigneeID)
	}
	return out
}

func handleCreatePullRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]

	if !checkPolicy(w, r, "pr:write", repoName, "") {
		return
	}

	var req combinev1.CreatePullRequestRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	if req.Title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title is required"})
		return
	}
	if req.SourceBranch == "" || req.TargetBranch == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source_branch and target_branch are required"})
		return
	}
	if req.SourceBranch == req.TargetBranch {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "source and target branches must differ"})
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr := domain.PullRequest{
		RepoID:       repo.ID,
		AuthorID:     identity.ID,
		Title:        req.Title,
		Body:         req.Body,
		SourceBranch: req.SourceBranch,
		TargetBranch: req.TargetBranch,
		Status:       domain.PullRequestStatusOpen,
		AssigneeID:   req.AssigneeId,
	}

	if err := store.CreatePullRequest(ctx, &pr); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create pull request"})
		return
	}

	writeProto(w, r, http.StatusCreated, pullRequestToProto(ctx, store, &pr))

	if wh, err := webhook.NewPullRequestOpenedEvent(ctx, identity, repo, &pr); err == nil {
		webhook.SendEvent(ctx, wh) //nolint:errcheck
	}
}

func handleGetPullRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:read", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}

	resp := pullRequestToProto(ctx, store, pr)
	be := backend.FromContext(ctx)
	if be != nil {
		if c, err := be.ResolvePullRequestCommits(ctx, repoName, pr); err == nil {
			resp.BaseSha, resp.HeadSha, resp.MergeBaseSha = c.BaseSHA, c.HeadSHA, c.MergeBaseSHA
		}
	}
	if pr.Status == domain.PullRequestStatusOpen {
		if be != nil {
			mergeable, err := be.IsPullRequestMergeable(ctx, repoName, pr.SourceBranch, pr.TargetBranch)
			if err == nil {
				resp.Mergeable = &mergeable
			}
		}
	}
	writeProto(w, r, http.StatusOK, resp)
}

func handleListPullRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:read", repoName, "") {
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	var opts domain.PullRequestListOptions
	if s := r.URL.Query().Get("status"); s != "" {
		status := domain.PullRequestStatus(s)
		opts.Status = &status
	}
	if a := r.URL.Query().Get("author"); a != "" {
		opts.AuthorID = &a
	}

	prs, err := store.ListPullRequests(ctx, repo.ID, opts)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list pull requests"})
		return
	}

	writeProtoList(w, r, http.StatusOK, protoList(prs, func(pr *domain.PullRequest) *combinev1.PullRequest {
		return pullRequestToProto(ctx, store, pr)
	}))
}

func handleUpdatePullRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:write", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	var req combinev1.UpdatePullRequestRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}

	if req.Title != nil {
		pr.Title = *req.Title
	}
	if req.Body != nil {
		pr.Body = *req.Body
	}
	if req.AssigneeId != nil {
		pr.AssigneeID = req.AssigneeId
	}

	var statusChanged bool
	if req.Status != nil {
		newStatus := domain.PullRequestStatus(*req.Status)
		// Only allow closing via PATCH — merging is via POST /merge.
		if newStatus == domain.PullRequestStatusClosed && pr.Status == domain.PullRequestStatusOpen {
			if be := backend.FromContext(ctx); be != nil {
				be.CapturePullRequestCommits(ctx, repoName, pr)
			}
			now := time.Now()
			pr.ClosedAt = &now
			pr.Status = newStatus
			statusChanged = true
		} else if newStatus == domain.PullRequestStatusOpen && pr.Status == domain.PullRequestStatusClosed {
			pr.ClosedAt = nil
			pr.Status = newStatus
			pr.BaseSHA, pr.HeadSHA = "", ""
		}
		// Ignore attempts to set status to "merged" via PATCH.
	}

	if err := store.UpdatePullRequest(ctx, pr); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update pull request"})
		return
	}

	writeProto(w, r, http.StatusOK, pullRequestToProto(ctx, store, pr))

	if statusChanged && pr.Status == domain.PullRequestStatusClosed {
		if wh, err := webhook.NewPullRequestClosedEvent(ctx, identity, repo, pr); err == nil {
			webhook.SendEvent(ctx, wh) //nolint:errcheck
		}
	}
}

func handleMergePullRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	identity := domain.IdentityFromContext(ctx)
	if identity == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	store := domain.StoreFromContext(ctx)
	be := backend.FromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	var req combinev1.MergePullRequestRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}

	method := domain.MergeMethod(req.MergeMethod)
	if method != domain.MergeMethodMerge && method != domain.MergeMethodSquash && method != domain.MergeMethodRebase {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "merge_method must be merge, squash, or rebase"})
		return
	}

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}
	if !checkPolicy(w, r, "pr:merge", repoName, pr.TargetBranch) {
		return
	}

	if err := be.CheckMerge(ctx, repoName, pr.TargetBranch); err != nil {
		writeMergeError(w, err)
		return
	}
	if req.ExpectedHeadSha == nil && repo.MergeCeiling == domain.MergeCeilingHuman {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "expected_head_sha is required by the merge policy of this repository",
			"code":  "invalid_request",
		})
		return
	}
	headSHA := req.GetExpectedHeadSha()
	if req.ExpectedHeadSha != nil && !isCommitSHA(headSHA) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expected_head_sha must be a full commit SHA", "code": "invalid_request"})
		return
	}

	if !repo.AllowsMergeMethod(method) {
		// Mirrors GitHub, which answers 405 for a merge method the repository
		// settings disallow.
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{
			"error": fmt.Sprintf("%s merges are not allowed on this repository", method),
		})
		return
	}

	if be.IsProtectedTrunkBranch(ctx, repo, pr.TargetBranch) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "target branch is protected by upstream sync; merge into a local integration branch or publish a feature branch to upstream",
		})
		return
	}

	if pr.Status != domain.PullRequestStatusOpen {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "pull request is not open"})
		return
	}

	mergeable, err := be.IsPullRequestMergeable(ctx, repoName, pr.SourceBranch, pr.TargetBranch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to check mergeability"})
		return
	}
	if !mergeable {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "pull request has conflicts"})
		return
	}

	message := req.Message
	if message == "" {
		message = fmt.Sprintf("Merge pull request #%d from %s\n\n%s", pr.Number, pr.SourceBranch, pr.Title)
	}

	// The tips before the merge keep the diff after the branch is gone.
	premerge := *pr
	be.CapturePullRequestCommits(ctx, repoName, &premerge)

	if _, err := be.MergePullRequest(ctx, repoName, pr.SourceBranch, pr.TargetBranch, headSHA, method, message); err != nil {
		writeMergeError(w, err)
		return
	}

	now := time.Now()
	pr.Status = domain.PullRequestStatusMerged
	pr.MergeMethod = &method
	pr.MergedBy = &identity.ID
	pr.MergedAt = &now
	pr.BaseSHA, pr.HeadSHA = premerge.BaseSHA, premerge.HeadSHA
	if err := store.UpdatePullRequest(ctx, pr); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update pull request"})
		return
	}

	closeReferencedIssues(ctx, store, repo, pr.Body, identity)

	writeProto(w, r, http.StatusOK, pullRequestToProto(ctx, store, pr))

	if wh, err := webhook.NewPullRequestMergedEvent(ctx, identity, repo, pr); err == nil {
		webhook.SendEvent(ctx, wh) //nolint:errcheck
	}
}

// writeMergeError answers a merge that was refused or failed.
func writeMergeError(w http.ResponseWriter, err error) {
	var moved *gitpkg.HeadMovedError
	switch {
	case errors.Is(err, domain.ErrMergeCeiling):
		writeMergeCeilingError(w, err)
	case errors.Is(err, domain.ErrProjectLeadsUnavailable):
		writeLeadsUnavailable(w, err)
	case errors.As(err, &moved):
		writeJSON(w, http.StatusConflict, map[string]string{"error": moved.Error(), "code": "head_sha_mismatch", "head_sha": moved.Actual})
	default:
		status, msg := mergePullRequestError(err)
		writeJSON(w, status, map[string]string{"error": msg})
	}
}

// writeMergeCeilingError answers a change that the merge ceiling refuses, on the
// routes whose refusals are an ApiError.
func writeMergeCeilingError(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error(), "code": "merge_policy_denied"})
}

var fullSHA = regexp.MustCompile(`^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

func isCommitSHA(s string) bool { return fullSHA.MatchString(s) }

func mergePullRequestError(err error) (int, string) {
	if errors.Is(err, gitpkg.ErrRefConflict) {
		return http.StatusConflict, "target branch moved concurrently, retry merge"
	}
	return http.StatusInternalServerError, "merge failed: " + err.Error()
}

func handlePullRequestDiff(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	be := backend.FromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:read", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}

	if wantsJSONDiff(r) {
		lim, ok := diffLimitsFromQuery(w, r)
		if !ok {
			return
		}
		sd, err := be.PullRequestStructuredDiff(ctx, repoName, pr, lim)
		if err != nil {
			writeGitError(w, r, err, "pull request branch")
			return
		}
		writePlain(w, r, http.StatusOK, diffToProto(sd))
		return
	}

	diff, err := be.DiffPullRequest(ctx, repoName, pr.SourceBranch, pr.TargetBranch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to compute diff"})
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(diff.Patch())) //nolint:errcheck
}

func handlePullRequestCommits(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	be := backend.FromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:read", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}

	commits, err := be.PullRequestCommits(ctx, repoName, pr.SourceBranch, pr.TargetBranch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list commits"})
		return
	}

	writePlainList(w, r, http.StatusOK, protoList(commits, func(c *gitpkg.Commit) *combinev1.RepoCommit {
		return &combinev1.RepoCommit{Sha: c.ID.String(), Message: c.Message, Author: c.Author.Name, Date: timestamppb.New(c.Author.When)}
	}), "short_sha", "author_email", "parents")
}

func handlePullRequestFiles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	be := backend.FromContext(ctx)
	repoName := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "pr:read", repoName, "") {
		return
	}
	number, _ := strconv.ParseInt(mux.Vars(r)["number"], 10, 64)

	repo, err := store.GetRepoByName(ctx, repoName)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	pr, err := store.GetPullRequestByNumber(ctx, repo.ID, number)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull request not found"})
		return
	}

	diff, err := be.PullRequestStructuredDiff(ctx, repoName, pr, domain.DefaultDiffLimits(""))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list changed files"})
		return
	}

	writePlainList(w, r, http.StatusOK, protoList(diff.Files, changedFileToProto))
}

func changedFileToProto(f domain.DiffFile) *combinev1.PullRequestFile {
	return &combinev1.PullRequestFile{
		Filename: f.Path, OldPath: f.OldPath, Additions: int32(f.Additions), Deletions: int32(f.Deletions),
		Status: f.Status, IsBinary: f.IsBinary, IsTruncated: f.IsTruncated,
	}
}

// wantsJSONDiff reports whether a diff request asks for the structured
// JSON diff: ?format=json, or an Accept header preferring application/json
// to text/plain. Plain text stays the default for the CLI.
func wantsJSONDiff(r *http.Request) bool {
	switch r.URL.Query().Get("format") {
	case "json":
		return true
	case "text", "patch":
		return false
	}
	jsonQ, textQ := -1.0, -1.0
	for _, part := range strings.Split(r.Header.Get("Accept"), ",") {
		fields := strings.Split(part, ";")
		media := strings.ToLower(strings.TrimSpace(fields[0]))
		q := 1.0
		for _, p := range fields[1:] {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(k, "q") {
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					q = f
				}
			}
		}
		switch media {
		case "application/json":
			jsonQ = max(jsonQ, q)
		case "text/plain":
			textQ = max(textQ, q)
		}
	}
	return jsonQ > 0 && jsonQ > textQ
}

func closeReferencedIssues(ctx context.Context, store domain.Store, repo *domain.Repo, text string, identity *domain.Identity) {
	nums := gitpkg.ParseClosingKeywords(text)
	for _, num := range nums {
		issue, err := store.GetIssueByNumber(ctx, repo.ID, num)
		if err != nil || issue.Status == domain.IssueStatusClosed {
			continue
		}
		now := time.Now()
		issue.Status = domain.IssueStatusClosed
		issue.Resolution = domain.IssueResolutionFixed
		issue.ClosedAt = &now
		if err := store.UpdateIssue(ctx, issue); err != nil {
			continue
		}
		if wh, err := webhook.NewIssueClosedEvent(ctx, identity, repo, issue, "fixed"); err == nil {
			webhook.SendEvent(ctx, wh) //nolint:errcheck
		}
	}
}
