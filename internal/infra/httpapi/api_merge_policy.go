package web

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

const maxMergePolicyBody = 64 << 10

// provisioningStatus is the HTTP status of each error code, as its contract
// documents it.
var provisioningStatus = map[commonv1.ProvisioningErrorCode]int{
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT:  http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN:   http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OPERATION_IN_PROGRESS: http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_SOURCE_NOT_PUBLIC:     http.StatusUnprocessableEntity,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IMPORT_REF_INVALID:    http.StatusUnprocessableEntity,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN:       http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED:      http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE:       http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED:   http.StatusForbidden,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED: http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED:  http.StatusUnprocessableEntity,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_LIMIT_EXCEEDED:        http.StatusUnprocessableEntity,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING:       http.StatusForbidden,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_HEAD_CHANGED:          http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT:       http.StatusBadRequest,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED:     http.StatusForbidden,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE: http.StatusConflict,
	commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE:           http.StatusServiceUnavailable,
}

func writeProvisioningError(w http.ResponseWriter, r *http.Request, code commonv1.ProvisioningErrorCode, message string) {
	writeProto(w, r, provisioningStatus[code], &commonv1.ProvisioningError{Code: code, Message: message})
}

// RegisterMergePolicyRoutes registers the routes that read and set who may merge
// into a repository (combine/v1/workflow_action.proto).
func RegisterMergePolicyRoutes(r *mux.Router) {
	r.HandleFunc("/provisioning/repos/{repo_id}/merge-policy", handleGetMergePolicy).Methods("GET")
	r.HandleFunc("/provisioning/repos/{repo_id}/merge-policy", handleSetMergePolicy).Methods("PUT")
	r.HandleFunc("/provisioning/repos/{repo_id}/contribution", handleGetContribution).Methods("GET")
}

// repoID returns the immutable ID of a repository as the API shows it.
func repoID(r *domain.Repo) string {
	if r.ID == 0 {
		return ""
	}
	return strconv.FormatInt(r.ID, 10)
}

func repoMergePolicy(r *domain.Repo) *combinev1.RepoMergePolicy {
	return &combinev1.RepoMergePolicy{
		RepoId:      repoID(r),
		MergePolicy: commonv1.MergePolicy(r.MergeCeiling),
		Revision:    r.MergeCeilingRevision,
		UpdatedAt:   protoTimePtr(r.MergeCeilingUpdatedAt),
	}
}

// mergePolicyRepo returns the repository of the request if allowed says yes. The
// refusal is the same when there is no such repository.
func mergePolicyRepo(w http.ResponseWriter, r *http.Request, denied string, allowed func(*domain.Repo) bool) *domain.Repo {
	raw := mux.Vars(r)["repo_id"]
	id, err := strconv.ParseInt(raw, 10, 64)
	if err == nil && strconv.FormatInt(id, 10) == raw {
		repo, err := domain.StoreFromContext(r.Context()).GetRepoByID(r.Context(), id)
		if err != nil && !errors.Is(err, domain.ErrRepoNotFound) {
			mergePolicyUnavailable(w, r, err)
			return nil
		}
		if err == nil && allowed(repo) {
			return repo
		}
	}
	writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, denied)
	return nil
}

func mergePolicyUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	log.FromContext(r.Context()).Error("merge policy request failed", "err", err)
	writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "The merge policy can't be read or changed now.")
}

func handleGetMergePolicy(w http.ResponseWriter, r *http.Request) {
	repo := mergePolicyRepo(w, r, "There is no such repository, or you may not read it.", func(repo *domain.Repo) bool {
		return authorize(r.Context(), "repo:read", repo.Name, "")
	})
	if repo != nil {
		writeProto(w, r, http.StatusOK, repoMergePolicy(repo))
	}
}

// handleGetContribution answers with the two repositories on the forge that a repository
// contributes with. The answer is empty for one that doesn't contribute through a fork.
func handleGetContribution(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	repo := mergePolicyRepo(w, r, "There is no such repository, or you may not read it.", func(repo *domain.Repo) bool {
		return authorize(ctx, "repo:read", repo.Name, "")
	})
	if repo == nil {
		return
	}
	c, err := domain.StoreFromContext(ctx).GetContribution(ctx, repo.ID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeProto(w, r, http.StatusOK, &combinev1.RepoContribution{})
	case err != nil:
		log.FromContext(ctx).Error("contribution request failed", "err", err)
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "The contribution can't be read now.")
	default:
		writeProto(w, r, http.StatusOK, grants.ShowContribution(c))
	}
}

func handleSetMergePolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	be := backend.FromContext(ctx)
	repo := mergePolicyRepo(w, r, "Only a person who administers the repository may set its merge policy, signed in directly.", func(repo *domain.Repo) bool {
		return be.CallerIsPerson(ctx) && isRepoAdminCaller(ctx, be, repo.Name)
	})
	if repo == nil {
		return
	}

	var req combinev1.SetRepoMergePolicyRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMergePolicyBody))
	if err == nil {
		err = wire.Unmarshal(body, &req)
	}
	ceiling := domain.MergeCeiling(req.MergePolicy)
	if err != nil || !ceiling.Known() {
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT,
			"The body needs merge_policy, a policy that this version of Combine knows, and expected_revision.")
		return
	}
	if req.ExpectedRevision != nil {
		repo, err = be.SetMergeCeiling(ctx, repo.ID, ceiling, *req.ExpectedRevision)
	}
	var denied *domain.MergeCeilingError
	switch {
	case errors.As(err, &denied):
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED, denied.Reason)
	case req.ExpectedRevision == nil, errors.Is(err, domain.ErrMergeCeilingStale):
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE,
			"expected_revision is not the current revision of the merge policy. Read it again.")
	case err != nil:
		mergePolicyUnavailable(w, r, err)
	default:
		writeProto(w, r, http.StatusOK, repoMergePolicy(repo))
	}
}
