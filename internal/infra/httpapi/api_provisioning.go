package web

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
)

const (
	maxProvisioningBody = 256 << 10

	// delegationContract names the calls on behalf of others in the service manifest,
	// and delegationBasePath is where they are served.
	delegationContract = "workfort.common.v1.delegation"
	delegationBasePath = "/api/v1/provisioning"
)

// RegisterProvisioningRoutes registers the routes that a service calls on behalf
// of a person (combine/v1/repo_provisioning.proto). Each asks the
// delegation.Gate first.
func RegisterProvisioningRoutes(r *mux.Router) {
	r.HandleFunc("/provisioning/preview", handlePreviewProvisioning).Methods("POST")
	r.HandleFunc("/provisioning/repos", handleProvisionRepo).Methods("POST")
	r.HandleFunc("/provisioning/imports", handleStartImport).Methods("POST")
	r.HandleFunc("/provisioning/imports/{operation_id}/status", handleGetImport).Methods("POST")
	r.HandleFunc("/provisioning/imports/{operation_id}/cancel", handleCancelImport).Methods("POST")
	r.HandleFunc("/provisioning/imports/{operation_id}/resume", handleResumeImport).Methods("POST")
	r.HandleFunc("/provisioning/webhooks", handleProvisionWebhook).Methods("POST")
	r.HandleFunc("/provisioning/repos/{repo_id}/conditional-delete", handleConditionalDeleteRepo).Methods("POST")
	r.HandleFunc("/provisioning/webhooks/{webhook_id}/conditional-delete", handleConditionalDeleteWebhook).Methods("POST")
}

func writeDelegationError(w http.ResponseWriter, r *http.Request, err *delegation.Error) {
	writeProto(w, r, provisioningStatus[err.Code], &commonv1.ProvisioningError{
		Code: err.Code, Message: err.Message, OperationId: err.OperationID, CurrentHeadSha: err.HeadSHA,
	})
}

func delegatingCaller(r *http.Request) domain.Caller {
	id, _ := domain.CallerFromContext(r.Context())
	return id
}

// writeProvisioned answers with resp, or with the refusal.
func writeProvisioned(w http.ResponseWriter, r *http.Request, status int, resp proto.Message, refused *delegation.Error) {
	if refused != nil {
		writeDelegationError(w, r, refused)
		return
	}
	writeProto(w, r, status, resp)
}

func handleProvisionRepo(w http.ResponseWriter, r *http.Request) {
	var req combinev1.ProvisionRepoRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	if req.GetRepo() == nil {
		req.Repo = &combinev1.CreateRepoRequest{}
	}
	caller := delegatingCaller(r)
	resp, refused := provisioning.FromContext(r.Context()).CreateRepo(r.Context(), caller, &req, showRepo(r.Context()))
	writeProvisioned(w, r, http.StatusCreated, resp, refused)
}

func handleStartImport(w http.ResponseWriter, r *http.Request) {
	var req combinev1.StartImportRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	resp, refused := provisioning.FromContext(r.Context()).StartImport(r.Context(), delegatingCaller(r), &req, showRepo(r.Context()))
	writeProvisioned(w, r, http.StatusAccepted, resp, refused)
}

func handleGetImport(w http.ResponseWriter, r *http.Request) {
	var req combinev1.GetImportRequest
	if !readDelegatedBody(w, r, &req) || !samePathID(w, r, "operation_id", req.GetOperationId()) {
		return
	}
	resp, refused := provisioning.FromContext(r.Context()).GetImport(r.Context(), delegatingCaller(r), &req, showRepo(r.Context()))
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleCancelImport(w http.ResponseWriter, r *http.Request) {
	var req combinev1.CancelImportRequest
	if !readDelegatedBody(w, r, &req) || !samePathID(w, r, "operation_id", req.GetOperationId()) {
		return
	}
	resp, refused := provisioning.FromContext(r.Context()).CancelImport(r.Context(), delegatingCaller(r), &req, showRepo(r.Context()))
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleResumeImport(w http.ResponseWriter, r *http.Request) {
	var req combinev1.ResumeImportRequest
	if !readDelegatedBody(w, r, &req) || !samePathID(w, r, "operation_id", req.GetOperationId()) {
		return
	}
	resp, refused := provisioning.FromContext(r.Context()).ResumeImport(r.Context(), delegatingCaller(r), &req, showRepo(r.Context()))
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleProvisionWebhook(w http.ResponseWriter, r *http.Request) {
	var req combinev1.ProvisionRepoWebhookRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	caller := delegatingCaller(r)
	resp, refused := provisioning.FromContext(r.Context()).CreateWebhook(r.Context(), caller, &req, webhookToProto)
	writeProvisioned(w, r, http.StatusCreated, resp, refused)
}

// samePathID requires that the path and the body name the same resource.
func samePathID(w http.ResponseWriter, r *http.Request, variable, id string) bool {
	if mux.Vars(r)[variable] == id {
		return true
	}
	writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "The path and the body name different resources.")
	return false
}

func handleConditionalDeleteRepo(w http.ResponseWriter, r *http.Request) {
	var req combinev1.ConditionalDeleteRepoRequest
	if !readDelegatedBody(w, r, &req) || !samePathID(w, r, "repo_id", req.GetRepoId()) {
		return
	}
	caller := delegatingCaller(r)
	resp, refused := provisioning.FromContext(r.Context()).DeleteRepo(r.Context(), caller, &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

func handleConditionalDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	var req combinev1.ConditionalDeleteRepoWebhookRequest
	if !readDelegatedBody(w, r, &req) || !samePathID(w, r, "webhook_id", strconv.FormatInt(req.GetWebhookId(), 10)) {
		return
	}
	caller := delegatingCaller(r)
	resp, refused := provisioning.FromContext(r.Context()).DeleteWebhook(r.Context(), caller, &req)
	writeProvisioned(w, r, http.StatusOK, resp, refused)
}

// readDelegatedBody decodes the body into m, which has a context. It refuses a
// context with fields of another one, which would otherwise be ignored.
func readDelegatedBody(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProvisioningBody))
	if err == nil {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "The body is not a valid request for this call.")
		return false
	}
	var members struct {
		Context map[string]json.RawMessage `json:"context"`
	}
	known := m.ProtoReflect().Descriptor().Fields().ByName("context").Message().Fields()
	if err = json.Unmarshal(body, &members); err == nil {
		for key := range members.Context {
			if known.ByName(protoreflect.Name(key)) == nil && known.ByJSONName(key) == nil {
				writeProvisioningError(w, r, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "The context has a field that this call doesn't take. This call takes another context.")
				return false
			}
		}
	}
	return true
}

// handlePreviewProvisioning says what a new repository would be like, by the
// person's own rights. It changes nothing.
func handlePreviewProvisioning(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req combinev1.PreviewRepoProvisioningRequest
	if !readDelegatedBody(w, r, &req) {
		return
	}
	claim, refused := delegation.Preview(req.GetContext())
	if refused != nil {
		writeDelegationError(w, r, refused)
		return
	}
	name := sanitize.Repo(req.GetName())
	validName := domain.ValidateRepo(name) == nil && sanitize.Repo(name) == name

	gate := delegation.FromContext(ctx)
	caller := delegatingCaller(r)
	grant, refused := gate.Authorize(ctx, caller, delegation.Request{
		Operation: delegation.PreviewRepo, Claim: claim, ProjectID: req.GetProjectId(), Target: name,
	})
	if refused != nil {
		writeDelegationError(w, r, refused)
		return
	}

	resp := &combinev1.PreviewRepoProvisioningResponse{}
	block := func(code, field, message string) {
		resp.BlockedReasons = append(resp.BlockedReasons, &commonv1.BlockedReason{Code: code, Message: message, Field: field})
	}
	if !validName {
		block("name_invalid", "name", "This can't be the name of a repository.")
	} else {
		taken, refused := gate.RepoNameTaken(ctx, name)
		if refused != nil {
			writeDelegationError(w, r, refused)
			return
		}
		if resp.NameAvailable = !taken; taken {
			block("name_taken", "name", "Another repository has this name.")
		}
		if !grant.MayCreate() {
			block("missing_right", "", "You have no right to create this repository for this team.")
		}
		audience, reasons, refused := gate.Audience(ctx, grant, req.GetRequestedAudience(), req.GetPlannedAgentIds())
		if refused != nil {
			writeDelegationError(w, r, refused)
			return
		}
		resp.Audience = audience
		resp.BlockedReasons = append(resp.BlockedReasons, reasons...)
	}
	if ceiling := domain.MergeCeiling(req.GetMergePolicy()); !ceiling.Known() || req.GetMergePolicy() == commonv1.MergePolicy_MERGE_POLICY_UNSPECIFIED {
		block("merge_policy_required", "merge_policy", "Choose who may merge into the main branch.")
	} else if ceiling == domain.MergeCeilingUpstream && req.GetSource() == nil && req.GetContribution() == nil {
		// Every branch of an empty repository could become the main one.
		block("first_push_blocked", "merge_policy", "With this merge policy nobody can make the first push into an empty repository.")
	}

	switch src := req.GetSource().(type) {
	case *combinev1.PreviewRepoProvisioningRequest_PublicUrl:
		info, reason := provisioning.FromContext(ctx).PreviewSource(ctx, src.PublicUrl)
		if resp.Source = info; reason != nil {
			resp.BlockedReasons = append(resp.BlockedReasons, reason)
		}
	case *combinev1.PreviewRepoProvisioningRequest_ImportRef:
		info, reason := provisioning.FromContext(ctx).PreviewImportRef(ctx, claim, src.ImportRef)
		if resp.Source = info; reason != nil {
			resp.BlockedReasons = append(resp.BlockedReasons, reason)
		}
	}
	contribution := req.GetContribution()
	if contribution != nil {
		if domain.MergeCeiling(req.GetMergePolicy()) != domain.MergeCeilingUpstream {
			block("merge_policy_denied", "merge_policy", "When contributing through a fork, only the upstream maintainers merge.")
		}
		if req.GetForgeGrantId() == "" {
			block("forge_grant_required", "forge_grant_id", "Contributing through a fork needs a person's access to the fork.")
		}
	}
	if req.GetForgeGrantId() != "" {
		source := ""
		if resp.GetSource() != nil {
			if source = req.GetPublicUrl(); req.GetImportRef() != "" {
				source = grants.FromContext(ctx).URL(resp.GetSource().GetProvider(), resp.GetSource().GetSourceName())
			}
		}
		pending := grants.Pending{
			Grant: req.GetForgeGrantId(), Owner: domain.CredentialOwner{Issuer: claim.Issuer, Subject: claim.Actor.ID},
			Team: claim.TeamID, Project: req.GetProjectId(),
		}
		g, canPublish, refused := grants.FromContext(ctx).Preview(ctx, pending, source)
		if resp.CanPublish = canPublish; g != nil {
			resp.ForgeGrant = grants.Show(g)
		}
		if refused != nil {
			block("forge_grant_unusable", "forge_grant_id", refused.Message)
		} else if contribution == nil && g.Fork() {
			block("contribution_required", "contribution", "This access is only for contributing through a fork.")
		} else if contribution != nil {
			if g, refused := grants.FromContext(ctx).ForContribution(ctx, pending, source, contribution); refused != nil {
				resp.CanPublish = false
				block("contribution_unverified", "contribution", refused.Message)
			} else {
				resp.Contribution = grants.ShowContribution(grants.Contribution(g, 0, contribution.GetUpstreamBaseRef()))
			}
		}
	}
	writeProto(w, r, http.StatusOK, resp)
}
