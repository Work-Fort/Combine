package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

// show returns the operation as the contract has it.
func show(a *domain.WorkflowAction) *combinev1.ForgeOperation {
	out := &combinev1.ForgeOperation{OperationId: a.ID, CreatedAt: timestamppb.New(a.CreatedAt), UpdatedAt: timestamppb.New(a.UpdatedAt)}
	switch a.State {
	case domain.WorkflowActionPending:
		out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_PENDING
	case domain.WorkflowActionRunning:
		out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_RUNNING
	case domain.WorkflowActionUnknown:
		out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_UNKNOWN_OUTCOME
	case domain.WorkflowActionSucceeded:
		out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED
	case domain.WorkflowActionFailed:
		out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_PERMANENT
		if a.Retryable {
			out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_RETRYABLE
		} else if commonv1.ProvisioningErrorCode(a.ErrorCode) == codeUnknown {
			out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_UNKNOWN_OUTCOME
		}
	}
	if f := failure(a); f != nil && a.State == domain.WorkflowActionFailed {
		out.Error = &commonv1.ProvisioningError{Code: f.Code, Message: f.Message, OperationId: f.OperationID, CurrentHeadSha: f.HeadSHA}
	}
	return out
}

// result reads the stored answer into m, if there is one.
func result(ctx context.Context, a *domain.WorkflowAction, m proto.Message) *delegation.Error {
	if a.State != domain.WorkflowActionSucceeded {
		return nil
	}
	return refusal(ctx, "read the answer of an operation", wire.Unmarshal([]byte(a.Result), m))
}

// Publish pushes one reviewed commit to a branch on a forge.
func (s *Service) Publish(ctx context.Context, caller domain.Caller, req *combinev1.PublishForkBranchRequest) (*combinev1.PublishForkBranchResponse, *delegation.Error) {
	a, refused := s.call(ctx, caller, req)
	if refused != nil {
		return nil, refused
	}
	out := &combinev1.PublishForkBranchResponse{}
	refused = result(ctx, a, out)
	out.Operation = show(a)
	return out, refused
}

// OpenPullRequest opens a pull request on a forge.
func (s *Service) OpenPullRequest(ctx context.Context, caller domain.Caller, req *combinev1.CreateUpstreamPullRequestRequest) (*combinev1.CreateUpstreamPullRequestResponse, *delegation.Error) {
	a, refused := s.call(ctx, caller, req)
	if refused != nil {
		return nil, refused
	}
	pr, refused := pullRequest(ctx, a)
	return &combinev1.CreateUpstreamPullRequestResponse{Operation: show(a), PullRequest: pr}, refused
}

// UpdatePullRequest changes the text of a pull request on a forge.
func (s *Service) UpdatePullRequest(ctx context.Context, caller domain.Caller, req *combinev1.UpdateUpstreamPullRequestRequest) (*combinev1.UpdateUpstreamPullRequestResponse, *delegation.Error) {
	a, refused := s.call(ctx, caller, req)
	if refused != nil {
		return nil, refused
	}
	pr, refused := pullRequest(ctx, a)
	return &combinev1.UpdateUpstreamPullRequestResponse{Operation: show(a), PullRequest: pr}, refused
}

func pullRequest(ctx context.Context, a *domain.WorkflowAction) (*combinev1.UpstreamPullRequestRef, *delegation.Error) {
	if a.State != domain.WorkflowActionSucceeded {
		return nil, nil
	}
	pr := &combinev1.UpstreamPullRequestRef{}
	return pr, result(ctx, a, pr)
}

// Merge merges a pull request, here or on a forge.
func (s *Service) Merge(ctx context.Context, caller domain.Caller, req *combinev1.WorkflowMergeRequest) (*combinev1.WorkflowMergeResponse, *delegation.Error) {
	a, refused := s.call(ctx, caller, req)
	if refused != nil {
		return nil, refused
	}
	out := &combinev1.WorkflowMergeResponse{}
	refused = result(ctx, a, out)
	out.Operation = show(a)
	return out, refused
}

// Status returns an operation to whoever started it, for the same work item.
func (s *Service) Status(ctx context.Context, caller domain.Caller, req *combinev1.GetForgeOperationRequest) (*combinev1.GetForgeOperationResponse, *delegation.Error) {
	if refused := s.notHere(); refused != nil {
		return nil, refused
	}
	claim, refused := delegation.Workflow(req.GetContext())
	if refused != nil {
		return nil, refused
	}
	a, err := s.cfg.Store.GetWorkflowAction(ctx, req.GetOperationId())
	if errors.Is(err, domain.ErrNotFound) {
		return nil, delegation.Denied("no such operation")
	}
	if err != nil {
		return nil, refusal(ctx, "read an operation", err)
	}
	repo, refused := s.repo(ctx, a.RepoID)
	if refused != nil {
		return nil, refused
	}
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, delegation.Request{
		Operation: delegation.ReadWorkflowAction, Claim: claim, ProjectID: repo.ProjectID, Target: repo.Name,
	}); refused != nil {
		return nil, refused
	}
	stored, err := newRequest(a.Operation)
	if err == nil {
		err = wire.Unmarshal([]byte(a.Request), stored)
	}
	if err != nil {
		return nil, refusal(ctx, "read an operation", err)
	}
	was := stored.(request).GetContext()
	if a.CallerID != caller.Subject || a.ActorIssuer != claim.Issuer || a.ActorSubject != claim.Actor.ID || a.TeamID != claim.TeamID ||
		was.GetInstanceId() != claim.InstanceID || was.GetWorkItemId() != claim.WorkItemID {
		return nil, delegation.Denied("the operation belongs to somebody else or to another work item")
	}

	out := &combinev1.GetForgeOperationResponse{Operation: show(a)}
	if a.State != domain.WorkflowActionSucceeded {
		return out, nil
	}
	switch a.Operation {
	case domain.CapDelegateWorkflowPublish:
		r := &combinev1.PublishForkBranchResponse{}
		refused = result(ctx, a, r)
		out.Result = &combinev1.GetForgeOperationResponse_Branch{Branch: r}
	case domain.CapDelegateWorkflowMerge:
		r := &combinev1.WorkflowMergeResponse{}
		refused = result(ctx, a, r)
		out.Result = &combinev1.GetForgeOperationResponse_Merge{Merge: r}
	default:
		r := &combinev1.UpstreamPullRequestRef{}
		refused = result(ctx, a, r)
		out.Result = &combinev1.GetForgeOperationResponse_PullRequest{PullRequest: r}
	}
	return out, refused
}

// publishing are the actions that a revoked publication takes away.
var publishing = []domain.ForgeGrantAction{
	domain.GrantPushBranch, domain.GrantOpenPullRequest, domain.GrantMerge, domain.GrantCreateRepository,
}

const revokedReason = "The person revoked the publication."

// Revoke takes the rights to publish out of a grant. It is only done once no write can
// happen any more, also none that was sent before. A repeated call says how it is now.
func (s *Service) Revoke(ctx context.Context, caller domain.Caller, req *combinev1.RevokeForgePublicationRequest) (*combinev1.RevokeForgePublicationResponse, *delegation.Error) {
	if refused := s.notHere(); refused != nil {
		return nil, refused
	}
	claim, refused := delegation.Revocation(req.GetActorIssuer(), req.GetActorSubject(), req.GetTeamId(), req.GetInstanceId())
	if refused != nil {
		return nil, refused
	}
	if key := req.GetIdempotencyKey(); strings.TrimSpace(key) == "" || utf8.RuneCountInString(key) > maxKey {
		return nil, invalid("idempotency_key is required, with at most 200 characters.")
	}
	id, ok := repoID(req.GetRepoId())
	if !ok || req.GetForgeGrantId() == "" {
		return nil, invalid("repo_id and forge_grant_id are required.")
	}
	// The repository may be gone or have moved to another project since. The grant says
	// what belongs together.
	if _, refused := s.cfg.Gate.Authorize(ctx, caller, delegation.Request{
		Operation: delegation.RevokePublication, Claim: claim, Target: "repository " + req.GetRepoId(),
	}); refused != nil {
		return nil, refused
	}
	g, err := s.cfg.Store.LockForgeGrant(ctx, req.GetForgeGrantId())
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, refusal(ctx, "read a grant", err)
	}
	if err != nil || g.RepoID != id || g.TeamID != claim.TeamID {
		return nil, delegation.Denied("the grant is not for this team and repository")
	}
	if refused := s.reserveRevocation(ctx, caller, claim, g, req); refused != nil {
		return nil, refused
	}

	settled := true
	if g.Live() {
		// It also stops what runs. If that isn't certain yet, this is repeated.
		if _, refused := s.cfg.Grants.Narrow(ctx, g.ID, publishing, revokedReason); refused != nil {
			settled = false
		}
		if g, err = s.cfg.Store.LockForgeGrant(ctx, g.ID); err != nil {
			return nil, refusal(ctx, "read a grant", err)
		}
	}
	if g.Live() && slices.ContainsFunc(publishing, g.Allows) {
		return nil, later("Combine can't take the rights away now. Try again.")
	}
	if !g.Live() {
		settled = g.Disposed
	}
	open, err := s.cfg.Store.ListOpenWorkflowActions(ctx)
	if err != nil {
		return nil, refusal(ctx, "list what is open", err)
	}
	for _, a := range open {
		if a.GrantID == g.ID && !a.SentAt.IsZero() && s.cfg.Now().Before(a.SentAt.Add(s.cfg.Settle)) {
			settled = false
		}
	}
	out := &combinev1.RevokeForgePublicationResponse{State: commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_RUNNING, Grant: grants.Show(g)}
	if settled {
		out.State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED
	}
	return out, nil
}

// reserveRevocation stores the key, so that nobody uses it for another grant.
func (s *Service) reserveRevocation(ctx context.Context, caller domain.Caller, claim delegation.Claim, g *domain.ForgeGrant, req *combinev1.RevokeForgePublicationRequest) *delegation.Error {
	hash, err := delegation.RequestHash(req, "idempotency_key")
	if err != nil {
		return invalid("The body is not a valid request for this call.")
	}
	key := domain.ProvisioningKey{
		CallerID: caller.Subject, ActorIssuer: claim.Issuer, ActorSubject: claim.Actor.ID, TeamID: claim.TeamID,
		Operation: domain.CapDelegateWorkflowRevoke, Key: req.GetIdempotencyKey(),
	}
	return refusal(ctx, "store a revocation", s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		old, err := tx.LockProvisioning(ctx, key)
		switch {
		case err == nil && old.RequestHash != hash:
			return refuse(codeConflict, "This key was used for another request.")
		case err == nil || !errors.Is(err, domain.ErrNotFound):
			return err
		}
		now := s.cfg.Now()
		op := &domain.ProvisioningOperation{ID: uuid.NewString(), ProvisioningKey: key, RequestHash: hash, ProjectID: g.ProjectID, CreatedAt: now}
		if ok, err := tx.ReserveProvisioning(ctx, op); err != nil || !ok {
			return errors.Join(err, map[bool]error{false: refuse(codeConflict, "This key is in use.")}[ok])
		}
		op.Done, op.ResourceID, op.Status, op.Result, op.DoneAt = true, g.ID, 200, "{}", now
		return tx.FinishProvisioning(ctx, op)
	}))
}
