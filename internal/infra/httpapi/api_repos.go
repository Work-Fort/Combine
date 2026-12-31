package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
)

// upstreamOnlyField names a set field that needs upstream, if any.
func upstreamOnlyField(req *combinev1.CreateRepoRequest) string {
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

// cloneURL returns the address to clone a repository from below the public URL
// base, or "" without one.
func cloneURL(base, repo string) string {
	if base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/" + sanitize.Repo(repo) + ".git"
}

// repoToProto returns r as the API shows it. The clone addresses are for people,
// so they never name the mTLS listener, which needs a client certificate.
func repoToProto(ctx context.Context, r *domain.Repo) *combinev1.Repo {
	settings := domain.ServerSettingsFromContext(ctx)
	out := &combinev1.Repo{
		Name:                   r.Name,
		Description:            r.Description,
		ProjectName:            r.ProjectName,
		ProjectId:              r.ProjectID,
		Private:                r.Private,
		Mirror:                 r.Mirror,
		Hidden:                 r.Hidden,
		UpstreamUrl:            r.UpstreamURL,
		UpstreamPublicBranches: r.UpstreamPublicBranches,
		UpstreamPublicTags:     r.UpstreamPublicTags,
		UpstreamAllowTrunkPush: r.UpstreamAllowTrunkPush,
		UpstreamLastSyncAt:     plainTimePtr(r.UpstreamLastSyncAt),
		UpstreamLastSyncStatus: r.UpstreamLastSyncStatus,
		UpstreamLastSyncError:  r.UpstreamLastSyncError,
		UpstreamEvents:         r.UpstreamEvents,
		AllowSquashMerge:       r.AllowSquashMerge,
		AllowMergeCommit:       r.AllowMergeCommit,
		AllowRebaseMerge:       r.AllowRebaseMerge,
		CreatedAt:              timestamppb.New(r.CreatedAt),
		UpdatedAt:              timestamppb.New(r.UpdatedAt),

		UpstreamAllowTrunkForcePush: r.UpstreamAllowTrunkForcePush,

		Id:                  repoID(r),
		MergePolicy:         commonv1.MergePolicy(r.MergeCeiling),
		MergePolicyRevision: r.MergeCeilingRevision,

		HttpUrl: cloneURL(settings.HTTP.PublicURL, r.Name),
		SshUrl:  cloneURL(settings.SSH.PublicURL, r.Name),
	}
	if r.UpstreamURL != "" {
		out.UpstreamSyncMode = r.UpstreamSyncMode
	}
	return out
}

// showRepo is repoToProto for the services that answer with a repository.
func showRepo(ctx context.Context) func(*domain.Repo) *combinev1.Repo {
	return func(r *domain.Repo) *combinev1.Repo { return repoToProto(ctx, r) }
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

	resp := make([]*combinev1.Repo, 0, len(repos))
	for _, repo := range repos {
		if !authorize(ctx, "repo:read", repo.Name, "") {
			continue
		}
		rr := repoToProto(ctx, repo)
		rr.DefaultBranch = repoDefaultBranch(be, repo.Name)
		resp = append(resp, rr)
	}
	writePlainList(w, r, http.StatusOK, resp)
}

func handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)

	var req combinev1.CreateRepoRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if req.Upstream == "" {
		if field := upstreamOnlyField(&req); field != "" {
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
		writeCreateRepoError(w, r, err)
		return
	}

	writePlain(w, r, http.StatusCreated, repoToProto(ctx, repo))
}

func writeCreateRepoError(w http.ResponseWriter, r *http.Request, err error) {
	var invalid *domain.InvalidRepoNameError
	switch {
	case errors.Is(err, domain.ErrRepoExist):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.As(err, &invalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": invalid.Error()})
	default:
		log.FromContext(r.Context()).Error("create repository failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create repository"})
	}
}

// createUpstreamRepo creates the repository on GitHub and a Combine
// repository tracking it. Creating forge repositories needs repo:forge_admin.
func createUpstreamRepo(w http.ResponseWriter, r *http.Request, be *backend.Backend, req *combinev1.CreateRepoRequest) {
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
	writePlain(w, r, http.StatusCreated, &combinev1.ImportRepoResponse{Repo: repoToProto(ctx, repo), Sync: syncToProto(syncRes)})
}

func writeCreateUpstreamError(w http.ResponseWriter, r *http.Request, err error) {
	var limited *domain.ForgeRateLimitError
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

	resp := repoToProto(ctx, repo)
	resp.DefaultBranch = repoDefaultBranch(be, repo.Name)
	writePlain(w, r, http.StatusOK, resp)
}

func handleUpdateRepo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:admin", name, "") {
		return
	}

	var req combinev1.UpdateRepoRequest
	if _, ok := readWireBody(w, r, &req); !ok {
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

	writePlain(w, r, http.StatusOK, repoToProto(ctx, repo))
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

// writeUpstreamStatus responds with the repo's upstream settings and status.
func writeUpstreamStatus(w http.ResponseWriter, r *http.Request, be *backend.Backend, repo *domain.Repo) {
	states, err := be.UpstreamPollStates(r.Context(), repo)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to read upstream poll status"})
		return
	}
	writePlain(w, r, http.StatusOK, upstreamToProto(repo, states))
}

func upstreamToProto(r *domain.Repo, states []*domain.UpstreamPollState) *combinev1.RepoUpstream {
	mode := r.UpstreamSyncMode
	if mode == "" {
		mode = domain.UpstreamSyncOff
	}
	return &combinev1.RepoUpstream{
		Repo:           r.Name,
		UpstreamUrl:    r.UpstreamURL,
		PublicBranches: r.UpstreamPublicBranches,
		PublicTags:     r.UpstreamPublicTags,
		SyncMode:       mode,
		AllowTrunkPush: r.UpstreamAllowTrunkPush,
		LastSyncAt:     plainTimePtr(r.UpstreamLastSyncAt),
		LastSyncStatus: r.UpstreamLastSyncStatus,
		LastSyncError:  r.UpstreamLastSyncError,

		AllowTrunkForcePush: r.UpstreamAllowTrunkForcePush,

		UpstreamEvents:  r.UpstreamEvents,
		ReleaseWorkflow: r.UpstreamReleaseWorkflow,
		EventSources: protoList(states, func(s *domain.UpstreamPollState) *combinev1.UpstreamEventSource {
			return &combinev1.UpstreamEventSource{
				Source: s.Source, Status: s.Status, Error: s.Error,
				LastPollAt: protoTime(s.LastPollAt), LastSuccessAt: protoTime(s.LastSuccessAt),
			}
		}),
	}
}

func syncToProto(s *backend.SyncResult) *combinev1.SyncUpstreamResponse {
	change := func(c backend.RefSyncChange) *combinev1.RefSyncChange {
		return &combinev1.RefSyncChange{Ref: c.Ref, Action: c.Action, OldOid: c.OldOID, NewOid: c.NewOID, Reason: c.Reason}
	}
	return &combinev1.SyncUpstreamResponse{
		Repo: s.Repo, UpstreamUrl: s.UpstreamURL, DryRun: s.DryRun,
		Branches: protoList(s.Branches, change), Tags: protoList(s.Tags, change),
	}
}

func unpublishToProto(u *backend.UnpublishResult) *combinev1.UnpublishBranchResponse {
	return &combinev1.UnpublishBranchResponse{
		Repo: u.Repo, UpstreamBranch: u.UpstreamBranch, UpstreamUrl: u.UpstreamURL, Commit: u.Commit,
		DryRun: u.DryRun, Deleted: u.Deleted, AlreadyGone: u.AlreadyGone,
	}
}

func writeUpstreamError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrMergeCeiling):
		writeMergeCeilingError(w, err)
	case errors.Is(err, domain.ErrProjectLeadsUnavailable):
		writeLeadsUnavailable(w, err)
	case errors.Is(err, domain.ErrRepoNotFound), errors.Is(err, domain.ErrReferenceNotExist):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, domain.ErrRepoExist):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, backend.ErrTrunkProtected):
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
	case errors.Is(err, backend.ErrUpstreamConflict), errors.Is(err, domain.ErrRefConflict):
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
	if authID, ok := domain.CallerFromContext(ctx); ok && !policy.ScopeAllows(authID.Scopes, "repo:admin") {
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

	var req combinev1.ImportRepoRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if !checkPolicy(w, r, "repo:admin", req.Name, "") {
		return
	}

	repo, syncRes, err := be.ImportUpstreamRepository(ctx, req.Name, domain.IdentityFromContext(ctx), backend.ImportUpstreamRequest{
		Name:                req.Name,
		UpstreamURL:         req.UpstreamUrl,
		Description:         req.Description,
		ProjectName:         req.ProjectName,
		Private:             req.Private,
		Hidden:              req.Hidden,
		PublicBranches:      req.PublicBranches,
		PublicTags:          req.PublicTags,
		SyncMode:            req.SyncMode,
		AllowTrunkPush:      req.AllowTrunkPush,
		AllowTrunkForcePush: req.AllowTrunkForcePush,
		UpstreamEvents:      req.UpstreamEvents,
		ReleaseWorkflow:     req.ReleaseWorkflow,
	})
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	writePlain(w, r, http.StatusCreated, &combinev1.ImportRepoResponse{Repo: repoToProto(ctx, repo), Sync: syncToProto(syncRes)})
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

	writeUpstreamStatus(w, r, be, repo)
}

func handleUpdateRepoUpstream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	if !checkPolicy(w, r, "repo:admin", name, "") {
		return
	}

	var req combinev1.UpdateRepoUpstreamRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}
	branches, okBranches := stringList(req.PublicBranches)
	tags, okTags := stringList(req.PublicTags)
	if !okBranches || !okTags {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	repo, err := be.UpdateRepoUpstream(ctx, name, backend.UpdateUpstreamRequest{
		UpstreamURL:         req.UpstreamUrl,
		PublicBranches:      branches,
		PublicTags:          tags,
		SyncMode:            req.SyncMode,
		AllowTrunkPush:      req.AllowTrunkPush,
		AllowTrunkForcePush: req.AllowTrunkForcePush,
		UpstreamEvents:      req.UpstreamEvents,
		ReleaseWorkflow:     req.ReleaseWorkflow,
	})
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	writeUpstreamStatus(w, r, be, repo)
}

func handleSyncRepoUpstream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	name := mux.Vars(r)["repo"]
	allowed, err := decide(ctx, "repo:admin", name, "")
	if !allowed {
		var mergeErr error
		if allowed, mergeErr = decide(ctx, "pr:merge", name, ""); err == nil {
			err = mergeErr
		}
	}
	if !allowed && err != nil {
		writeLeadsUnavailable(w, err)
		return
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}

	var req combinev1.SyncUpstreamRequest
	if r.ContentLength > 0 {
		if _, ok := readWireBody(w, r, &req); !ok {
			return
		}
	}

	res, err := be.SyncUpstream(ctx, name, backend.SyncOptions{DryRun: req.DryRun})
	if err != nil {
		if errors.Is(err, backend.ErrUpstreamConflict) && res != nil {
			writePlain(w, r, http.StatusConflict, &combinev1.SyncUpstreamConflict{Error: err.Error(), Sync: syncToProto(res)})
			return
		}
		writeUpstreamError(w, err)
		return
	}

	writePlain(w, r, http.StatusOK, syncToProto(res))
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

	var req combinev1.UnpublishBranchRequest
	if _, ok := readWireBody(w, r, &req); !ok {
		return
	}

	res, err := be.UnpublishBranch(ctx, name, backend.UnpublishBranchOptions{
		UpstreamBranch: req.UpstreamBranch,
		ExpectedSHA:    req.ExpectedSha,
		DryRun:         req.DryRun,
		Caller:         domain.IdentityFromContext(ctx),
	})
	if err != nil {
		writeUpstreamError(w, err)
		return
	}

	writePlain(w, r, http.StatusOK, unpublishToProto(res))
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
	writeProto(w, r, http.StatusOK, upstreamEventPageAnswer(page))
}
