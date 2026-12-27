// Package delegation decides about calls that a service makes on behalf of a
// person or an agent, by the rules of workfort/common/v1/delegation.proto. Every
// route that takes one of its contexts asks the Gate here.
package delegation

import (
	"fmt"
	"strings"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// AgentIssuer is the actor_issuer of every agent. It names the set of IDs that
// Hive gives to the agents of this fort, and proves nothing.
const AgentIssuer = "urn:workfort:hive:agents"

// maxField bounds each text of a context, which goes to the audit trail.
const maxField = 512

// Error is a refusal, as the contract defines it.
type Error struct {
	Code commonv1.ProvisioningErrorCode
	// Message is safe to show to the caller and to whom it acts for.
	Message string
	// OperationID is the operation to reconcile, with OUTCOME_UNKNOWN.
	OperationID string
	// HeadSHA is where the branch is now, with HEAD_CHANGED.
	HeadSHA string
	// Retryable says that the same call may succeed later. UNAVAILABLE always is.
	Retryable bool
	// reason is for the audit trail and the log only.
	reason string
}

func (e *Error) Error() string {
	if e.reason != "" {
		return e.reason
	}
	return e.Message
}

func invalidContext(format string, args ...any) *Error {
	return &Error{Code: commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, Message: fmt.Sprintf(format, args...)}
}

// denied is the same answer for every reason, because the contract says that it
// must not tell which check failed.
func denied(reason string) *Error {
	return &Error{
		Code:    commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED,
		Message: "This isn't allowed for this service, this person or agent, and this team.", reason: reason,
	}
}

// Denied is the refusal for something that the caller may not know more about. The
// reason is for the log only.
func Denied(reason string) *Error { return denied(reason) }

func unavailable(message, reason string) *Error {
	return &Error{Code: commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, Message: message, reason: reason}
}

// ContextKind is one of the three contexts.
type ContextKind int

// The kinds of context. An operation takes exactly one.
const (
	PreviewContext ContextKind = iota + 1
	ExecutionContext
	WorkflowContext
	// RevocationContext is that of a call that only takes rights away.
	RevocationContext
)

// Claim is a valid context: who acts, for which team, and why. It is what the
// caller says, not a permission.
type Claim struct {
	kind ContextKind

	Issuer string
	// Actor keeps the kind, so that an agent is never looked up as a person.
	Actor  domain.Principal
	TeamID string

	PlanID, RunID, StepID            string
	InstanceID, WorkItemID, ActionID string
	Target                           *commonv1.WorkflowActionTarget
	PolicyRevision                   int64
}

// Preview reads the context of a call that changes nothing.
func Preview(c *commonv1.DelegatedPreviewContext) (Claim, *Error) {
	out := Claim{kind: PreviewContext, Issuer: c.GetActorIssuer(), Actor: person(c.GetActorSubject()), TeamID: c.GetTeamId()}
	return out, out.check()
}

// Execution reads the context of a step of a provisioning run.
func Execution(c *commonv1.DelegatedExecutionContext) (Claim, *Error) {
	out := Claim{
		kind: ExecutionContext, Issuer: c.GetActorIssuer(), Actor: person(c.GetActorSubject()), TeamID: c.GetTeamId(),
		PlanID: c.GetPlanId(), RunID: c.GetRunId(), StepID: c.GetStepId(),
	}
	return out, out.check(field{"plan_id", out.PlanID}, field{"run_id", out.RunID}, field{"step_id", out.StepID})
}

// Workflow reads the context of an action of a work item.
func Workflow(c *commonv1.WorkflowActionContext) (Claim, *Error) {
	out := Claim{
		kind: WorkflowContext, Issuer: c.GetActorIssuer(), TeamID: c.GetTeamId(),
		InstanceID: c.GetInstanceId(), WorkItemID: c.GetWorkItemId(), ActionID: c.GetActionId(),
		Target: c.GetTarget(), PolicyRevision: c.GetPolicyRevision(),
	}
	switch c.GetActorKind() {
	case commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN:
		out.Actor = person(c.GetActorSubject())
	case commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_AGENT:
		out.Actor = domain.Principal{Kind: domain.PrincipalAgent, ID: c.GetActorSubject()}
	default:
		return out, invalidContext("context.actor_kind must say whether a person or an agent acts.")
	}
	t := c.GetTarget()
	if err := out.check(
		field{"instance_id", out.InstanceID}, field{"work_item_id", out.WorkItemID}, field{"action_id", out.ActionID},
		field{"target.provider", t.GetProvider()}, field{"target.repo_id", t.GetRepoId()},
		field{"target.base_ref", t.GetBaseRef()}, field{"target.expected_head_sha", t.GetExpectedHeadSha()},
	); err != nil {
		return out, err
	}
	if out.PolicyRevision <= 0 {
		return out, invalidContext("context.policy_revision is required.")
	}
	return out, nil
}

// Revocation reads who revoked something for a workflow instance.
func Revocation(issuer, subject, teamID, instanceID string) (Claim, *Error) {
	out := Claim{kind: RevocationContext, Issuer: issuer, Actor: person(subject), TeamID: teamID, InstanceID: instanceID}
	return out, out.check(field{"instance_id", instanceID})
}

func person(subject string) domain.Principal {
	return domain.Principal{Kind: domain.PrincipalUser, ID: subject}
}

type field struct{ name, value string }

// check requires the fields that every context has, and more.
func (c Claim) check(more ...field) *Error {
	for _, f := range append([]field{{"actor_issuer", c.Issuer}, {"actor_subject", c.Actor.ID}, {"team_id", c.TeamID}}, more...) {
		switch {
		case strings.TrimSpace(f.value) == "":
			return invalidContext("context.%s is required.", f.name)
		case len(f.value) > maxField:
			return invalidContext("context.%s is too long.", f.name)
		}
	}
	return nil
}
