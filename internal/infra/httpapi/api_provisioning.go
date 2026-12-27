package web

import (
	"encoding/json"
	"io"
	"net/http"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

const maxProvisioningBody = 256 << 10

// RegisterProvisioningRoutes registers the routes that a service calls on behalf
// of a person (combine/v1/repo_provisioning.proto). Each asks the
// delegation.Gate first.
func RegisterProvisioningRoutes(r *mux.Router) {
	r.HandleFunc("/provisioning/preview", handlePreviewProvisioning).Methods("POST")
}

func writeDelegationError(w http.ResponseWriter, r *http.Request, err *delegation.Error) {
	writeProvisioningError(w, r, err.Code, err.Message)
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
	name := utils.SanitizeRepo(req.GetName())
	validName := utils.ValidateRepo(name) == nil && utils.SanitizeRepo(name) == name

	gate := delegation.FromContext(ctx)
	caller, _ := auth.IdentityFromContext(ctx)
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
	}

	// These come with later versions. Until then nothing about them is looked up.
	switch req.GetSource().(type) {
	case *combinev1.PreviewRepoProvisioningRequest_PublicUrl:
		block("source_unsupported", "public_url", "This server can't import repositories this way yet.")
	case *combinev1.PreviewRepoProvisioningRequest_ImportRef:
		block("source_unsupported", "import_ref", "This server can't import repositories this way yet.")
	}
	if req.GetContribution() != nil {
		block("contribution_unsupported", "contribution", "This server can't contribute through a fork yet.")
	}
	if req.GetForgeGrantId() != "" {
		block("forge_grant_unsupported", "forge_grant_id", "This server can't use a grant for another forge yet.")
	}
	writeProto(w, r, http.StatusOK, resp)
}
