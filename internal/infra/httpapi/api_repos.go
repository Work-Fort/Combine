package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/github"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

type createRepoRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Private     bool   `json:"private,omitempty"`
	ProjectName string `json:"project_name,omitempty"`

	// Upstream (OWNER/REPO) creates the repository on GitHub too and
	// tracks it; the fields below configure the tracking and need it.
	Upstream            string   `json:"upstream,omitempty"`
	PublicBranches      []string `json:"public_branches,omitempty"`
	PublicTags          []string `json:"public_tags,omitempty"`
	SyncMode            string   `json:"sync_mode,omitempty"`
	AllowTrunkPush      bool     `json:"allow_trunk_push,omitempty"`
	AllowTrunkForcePush bool     `json:"allow_trunk_force_push,omitempty"`
	UpstreamEvents      bool     `json:"upstream_events,omitempty"`
	ReleaseWorkflow     string   `json:"release_workflow,omitempty"`
}

// upstreamOnlyField names a set field that needs upstream, if any.
func (req *createRepoRequest) upstreamOnlyField() string {
	switch {
	case len(req.PublicBranches) > 0:
		return "public_branches"
	case len(req.PublicTags) > 0:
		return "public_tags"
	case req.SyncMode != "":
		return "sync_mode"
	case req.AllowTrunkPush:
		return "allow_trunk_push"
	case req.AllowTrunkForcePush:
		return "allow_trunk_force_push"
	case req.UpstreamEvents:
		return "upstream_events"
	case req.ReleaseWorkflow != "":
		return "release_workflow"
	}
	return ""
}

type updateRepoRequest struct {
	Description *string `json:"description,omitempty"`
	Private     *bool   `json:"private,omitempty"`
	Hidden      *bool   `json:"hidden,omitempty"`
	ProjectName *string `json:"project_name,omitempty"`

	AllowSquashMerge *bool `json:"allow_squash_merge,omitempty"`
	AllowMergeCommit *bool `json:"allow_merge_commit,omitempty"`
	AllowRebaseMerge *bool `json:"allow_rebase_merge,omitempty"`
}

type repoResponse struct {
	Name                   string     `json:"name"`
	Description            string     `json:"description"`
	ProjectName            string     `json:"project_name"`
	Private                bool       `json:"private"`
	Mirror                 bool       `json:"mirror"`
	Hidden                 bool       `json:"hidden"`
	UpstreamURL            string     `json:"upstream_url,omitempty"`
	UpstreamPublicBranches []string   `json:"upstream_public_branches,omitempty"`
	UpstreamPublicTags     []string   `json:"upstream_public_tags,omitempty"`
	UpstreamSyncMode       string     `json:"upstream_sync_mode,omitempty"`
	UpstreamAllowTrunkPush bool       `json:"upstream_allow_trunk_push,omitempty"`
	UpstreamLastSyncAt     *time.Time `json:"upstream_last_sync_at,omitempty"`
	UpstreamLastSyncStatus string     `json:"upstream_last_sync_status,omitempty"`
	UpstreamLastSyncError  string     `json:"upstream_last_sync_error,omitempty"`
	UpstreamEvents         bool       `json:"upstream_events"`
	AllowSquashMerge       bool       `json:"allow_squash_merge"`
	AllowMergeCommit       bool       `json:"allow_merge_commit"`
	AllowRebaseMerge       bool       `json:"allow_rebase_merge"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`

	UpstreamAllowTrunkForcePush bool `json:"upstream_allow_trunk_force_push,omitempty"`

	DefaultBranch string `json:"default_branch,omitempty"`
}

func repoToResponse(r *domain.Repo) repoResponse {
	resp := repoResponse{
		Name:                   r.Name,
		Description:            r.Description,
		ProjectName:            r.ProjectName,
		Private:                r.Private,
		Mirror:                 r.Mirror,
		Hidden:                 r.Hidden,
		UpstreamURL:            r.UpstreamURL,
		UpstreamPublicBranches: r.UpstreamPublicBranches,
		UpstreamPublicTags:     r.UpstreamPublicTags,
		UpstreamAllowTrunkPush: r.UpstreamAllowTrunkPush,
		UpstreamLastSyncAt:     r.UpstreamLastSyncAt,
		UpstreamLastSyncStatus: r.UpstreamLastSyncStatus,
		UpstreamLastSyncError:  r.UpstreamLastSyncError,
		UpstreamEvents:         r.UpstreamEvents,
		AllowSquashMerge:       r.AllowSquashMerge,
		AllowMergeCommit:       r.AllowMergeCommit,
		AllowRebaseMerge:       r.AllowRebaseMerge,
		CreatedAt:              r.CreatedAt,
		UpdatedAt:              r.UpdatedAt,

		UpstreamAllowTrunkForcePush: r.UpstreamAllowTrunkForcePush,
	}
	if r.UpstreamURL != "" {
		resp.UpstreamSyncMode = r.UpstreamSyncMode
	}
	return resp
}

// RegisterRepoRoutes registers the repo CRUD and upstream sync REST API routes on the given router.
func RegisterRepoRoutes(r *mux.Router) {
	r.HandleFunc("/repos", handleListRepos).Methods("GET")
	r.HandleFunc("/repos", handleCreateRepo).Methods("POST")
	r.HandleFunc("/repos/import", handleImportRepo).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/upstream/publish", handlePublishUpstreamBranch).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/upstream/unpublish", handleUnpublishUpstreamBranch).Methods("POST")
	r.HandleFunc("/repos/{repo:.+}/upstream/events", handleListUpstreamEvents).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream", handleGetRepoUpstream).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/upstream", handleUpdateRepoUpstream).Methods("PATCH")
	r.HandleFunc("/repos/{repo:.+}/sync", handleSyncRepoUpstream).Methods("POST")
	registerBrowseRoutes(r)
	registerForgeRoutes(r)
	registerForgeCIRoutes(r)
	registerForgePRRoutes(r)
	r.HandleFunc("/repos/{repo:.+}", handleGetRepo).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}", handleUpdateRepo).Methods("PATCH")
	r.HandleFunc("/repos/{repo:.+}", handleDeleteRepo).Methods("DELETE")
}

func handleListRepos(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)

	repos, err := be.Repositories(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list repositories"})
		return
	}

	resp := make([]repoResponse, 0, len(repos))
	for _, repo := range repos {
		if !authorize(ctx, "repo:read", repo.Name, "") {
			continue
		}
		rr := repoToResponse(repo)
		rr.DefaultBranch = repoDefaultBranch(be, repo.Name)
		resp = append(resp, rr)
	}
	writeJSON(w, http.StatusOK, resp)
}

func handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)

	var req createRepoRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if req.Upstream == "" {
		if field := req.upstreamOnlyField(); field != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": field + " needs upstream"})
			return
		}
	}
	if !checkPolicy(w, r, "repo:admin", req.Name, "") {
		return
	}
	if req.Upstream != "" {
		createUpstreamRepo(w, r, be, &req)
		return
	}

	opts := domain.RepoOptions{
		Description: req.Description,
		Private:     req.Private,
		ProjectName: req.ProjectName,
	}

	repo, err := be.CreateRepository(ctx, req.Name, nil, opts)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create repository"})
		return
	}

	writeJSON(w, http.StatusCreated, repoToResponse(repo))
}

// createUpstreamRepo creates the repository on GitHub and a Combine
// repository tracking it. Creating forge repositories needs repo:forge_admin.
func createUpstreamRepo(w http.ResponseWriter, r *http.Request, be *backend.Backend, req *createRepoRequest) {
	ctx := r.Context()
	if !authorizeForgeAdmin(ctx, req.Name) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: creating an upstream repository needs " + policy.CapRepoForgeAdmin})
		return
	}
	repo, syncRes, err := be.CreateUpstreamRepository(ctx, req.Name, domain.IdentityFromContext(ctx), backend.CreateUpstreamRepoRequest{
		Name:                req.Name,
		Upstream:            req.Upstream,
		Description:         req.Description,
		ProjectName:         req.ProjectName,
		Private:             req.Private,
		PublicBranches:      req.PublicBranches,
		PublicTags:          req.PublicTags,
		SyncMode:            req.SyncMode,
		AllowTrunkPush:      req.AllowTrunkPush,
		AllowTrunkForcePush: req.AllowTrunkForcePush,
		UpstreamEvents:      req.UpstreamEvents,
		ReleaseWorkflow:     req.ReleaseWorkflow,
	})
	if err != nil {
		writeCreateUpstreamError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"repo": repoToResponse(repo),
		"sync": syncRes,
	})
}

func writeCreateUpstreamError(w http.ResponseWriter, r *http.Request, err error) {
	var limited *github.RateLimitError
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, domain.ErrForgeRepoExists), errors.Is(err, domain.ErrRepoExist):
		status = http.StatusConflict
	case errors.Is(err, backend.ErrUpstreamValidation):
		status = http.StatusBadRequest
	case errors.As(err, &limited):
		status = http.StatusServiceUnavailable
	case errors.Is(err, domain.ErrForgeAccessDenied), errors.Is(err, domain.ErrForgeTokenUnavailable),
		errors.Is(err, domain.ErrForgeRepoNotFound), errors.Is(err, domain.ErrUnsupported):
		status = http.StatusBadGateway
	default:
		log.FromContext(r.Context()).Error("create upstream repository failed", "err", err)
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func handleGetRepo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}

	repo, err := be.Repository(ctx, name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	resp := repoToResponse(repo)
	resp.DefaultBranch = repoDefaultBranch(be, repo.Name)
	writeJSON(w, http.StatusOK, resp)
}

func handleUpdateRepo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:admin", name, "") {
		return
	}

	var req updateRepoRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	if req.Description != nil {
		if err := be.SetDescription(ctx, name, *req.Description); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update description"})
			return
		}
	}
	if req.Private != nil {
		if err := be.SetPrivate(ctx, name, *req.Private); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update private flag"})
			return
		}
	}
	if req.Hidden != nil {
		if err := be.SetHidden(ctx, name, *req.Hidden); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update hidden flag"})
			return
		}
	}
	if req.ProjectName != nil {
		if err := be.SetProjectName(ctx, name, *req.ProjectName); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update project name"})
			return
		}
	}

	if upd := (backend.MergePolicyUpdate{
		AllowSquashMerge: req.AllowSquashMerge,
		AllowMergeCommit: req.AllowMergeCommit,
		AllowRebaseMerge: req.AllowRebaseMerge,
	}); !upd.IsZero() {
		if err := be.SetMergePolicy(ctx, name, upd); err != nil {
			if errors.Is(err, backend.ErrMergePolicyInvalid) {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update merge method policy"})
			return
		}
	}

	// Fetch the updated repo to return
	repo, err := be.Repository(ctx, name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	writeJSON(w, http.StatusOK, repoToResponse(repo))
}

func handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:admin", name, "") {
		return
	}

	if err := be.DeleteRepository(ctx, name); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete repository"})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

type upstreamStatusResponse struct {
	Repo           string     `json:"repo"`
	UpstreamURL    string     `json:"upstream_url"`
	PublicBranches []string   `json:"public_branches"`
	PublicTags     []string   `json:"public_tags"`
	SyncMode       string     `json:"sync_mode"`
	AllowTrunkPush bool       `json:"allow_trunk_push"`
	LastSyncAt     *time.Time `json:"last_sync_at,omitempty"`
	LastSyncStatus string     `json:"last_sync_status,omitempty"`
	LastSyncError  string     `json:"last_sync_error,omitempty"`

	AllowTrunkForcePush bool `json:"allow_trunk_force_push"`

	UpstreamEvents  bool                     `json:"upstream_events"`
	ReleaseWorkflow string                   `json:"release_workflow"`
	EventSources    []upstreamSourceResponse `json:"event_sources"`
}

// upstreamSourceResponse is the last poll status of one upstream event source.
type upstreamSourceResponse struct {
	Source        string     `json:"source"`
	Status        string     `json:"status"`
	Error         string     `json:"error,omitempty"`
	LastPollAt    *time.Time `json:"last_poll_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// writeUpstreamStatus responds with the repo's upstream settings and status.
func writeUpstreamStatus(ctx context.Context, w http.ResponseWriter, be *backend.Backend, repo *domain.Repo) {
	resp := upstreamFromRepo(repo)
	states, err := be.UpstreamPollStates(ctx, repo)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to read upstream poll status"})
		return
	}
	for _, s := range states {
		resp.EventSources = append(resp.EventSources, upstreamSourceResponse{
			Source: s.Source, Status: s.Status, Error: s.Error,
			LastPollAt: timePtr(s.LastPollAt), LastSuccessAt: timePtr(s.LastSuccessAt),
		})
	}
	writeJSON(w, http.StatusOK, resp)
}

type syncUpstreamRequest struct {
	DryRun bool `json:"dry_run,omitempty"`
}

func upstreamFromRepo(r *domain.Repo) upstreamStatusResponse {
	branches := r.UpstreamPublicBranches
	if branches == nil {
		branches = []string{}
	}
	tags := r.UpstreamPublicTags
	if tags == nil {
		tags = []string{}
	}
	mode := r.UpstreamSyncMode
	if mode == "" {
		mode = domain.UpstreamSyncOff
	}
	return upstreamStatusResponse{
		Repo:           r.Name,
		UpstreamURL:    r.UpstreamURL,
		PublicBranches: branches,
		PublicTags:     tags,
		SyncMode:       mode,
		AllowTrunkPush: r.UpstreamAllowTrunkPush,
		LastSyncAt:     r.UpstreamLastSyncAt,
		LastSyncStatus: r.UpstreamLastSyncStatus,
		LastSyncError:  r.UpstreamLastSyncError,

		AllowTrunkForcePush: r.UpstreamAllowTrunkForcePush,

		UpstreamEvents:  r.UpstreamEvents,
		ReleaseWorkflow: r.UpstreamReleaseWorkflow,
		EventSources:    []upstreamSourceResponse{},
	}
}

func writeUpstreamError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrRepoNotFound), errors.Is(err, gitpkg.ErrReferenceNotExist):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, domain.ErrRepoExist):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, backend.ErrTrunkProtected):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
	case errors.Is(err, backend.ErrUpstreamConflict), errors.Is(err, gitpkg.ErrRefConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, backend.ErrUpstreamValidation):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}
}

func isRepoAdminCaller(ctx context.Context, be *backend.Backend, repoName string) bool {
	if policy.ActiveFromContext(ctx) != nil {
		return authorize(ctx, "repo:admin", repoName, "")
	}
	if authID, ok := auth.IdentityFromContext(ctx); ok && !policy.ScopeAllows(authID.Scopes, "repo:admin") {
		return false
	}
	id := domain.IdentityFromContext(ctx)
	if id != nil && id.IsAdmin {
		return true
	}
	return be.AccessLevelForIdentity(ctx, repoName, id) >= domain.AdminAccess
}

func handleImportRepo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)

	var req backend.ImportUpstreamRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if !checkPolicy(w, r, "repo:admin", req.Name, "") {
		return
	}

	repo, syncRes, err := be.ImportUpstreamRepository(ctx, req.Name, domain.IdentityFromContext(ctx), req)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"repo": repoToResponse(repo),
		"sync": syncRes,
	})
}

func handleGetRepoUpstream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}

	repo, err := be.Repository(ctx, name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}

	writeUpstreamStatus(ctx, w, be, repo)
}

func handleUpdateRepoUpstream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:admin", name, "") {
		return
	}

	var req backend.UpdateUpstreamRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	repo, err := be.UpdateRepoUpstream(ctx, name, req)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	writeUpstreamStatus(ctx, w, be, repo)
}

func handleSyncRepoUpstream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !authorize(ctx, "repo:admin", name, "") && !authorize(ctx, "pr:merge", name, "") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	var req syncUpstreamRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
	}

	res, err := be.SyncUpstream(ctx, name, backend.SyncOptions{DryRun: req.DryRun})
	if err != nil {
		if errors.Is(err, backend.ErrUpstreamConflict) && res != nil {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": err.Error(),
				"sync":  res,
			})
			return
		}
		writeUpstreamError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func handlePublishUpstreamBranch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !authorize(ctx, "repo:admin", name, "") && !authorize(ctx, "pr:write", name, "") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	var req combinev1.PublishBranchRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}

	res, err := be.PublishBranch(ctx, name, backend.PublishBranchOptions{
		Branch:         req.Branch,
		UpstreamBranch: req.UpstreamBranch,
		DryRun:         req.DryRun,
		ForceWithLease: req.ForceWithLease,
		CallerIsAdmin:  isRepoAdminCaller(ctx, be, name),
		Caller:         domain.IdentityFromContext(ctx),
	})
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	writeProto(w, r, http.StatusOK, publishToProto(res))
}

// handleUnpublishUpstreamBranch deletes one published branch on the upstream.
// It needs the same permission as publishing a feature branch.
func handleUnpublishUpstreamBranch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !authorize(ctx, "repo:admin", name, "") && !authorize(ctx, "pr:write", name, "") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	var req backend.UnpublishBranchOptions
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	req.Caller = domain.IdentityFromContext(ctx)

	res, err := be.UnpublishBranch(ctx, name, req)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, res)
}

const (
	defaultEventsLimit = 100
	maxEventsLimit     = 500
)

// handleListUpstreamEvents returns a page of the repo's upstream event feed.
func handleListUpstreamEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:read", name, "") {
		return
	}

	var after int64
	limit := defaultEventsLimit
	var err error
	if v := r.URL.Query().Get("after"); v != "" {
		if after, err = strconv.ParseInt(v, 10, 64); err != nil || after < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "after must be a non-negative integer"})
			return
		}
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > maxEventsLimit {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be between 1 and 500"})
			return
		}
	}

	page, err := be.UpstreamEvents(ctx, name, after, limit)
	if errors.Is(err, domain.ErrRepoNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list upstream events"})
		return
	}
	writeJSON(w, http.StatusOK, page)
}
