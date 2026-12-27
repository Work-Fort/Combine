package domain

import "time"

// Outcomes of a call on behalf of someone else.
const (
	DelegationAllowed = "allowed"
	DelegationRefused = "refused"
)

// DelegationAudit records one call that a service made on behalf of a person or
// an agent, with both identities.
type DelegationAudit struct {
	ID string
	// CallerID is the service that called, as its credential proves.
	CallerID         string
	CallerAuthMethod string
	// The actor is whom the service named.
	ActorIssuer  string
	ActorSubject string
	// ActorKind is PrincipalUser or PrincipalAgent.
	ActorKind string
	// Operation is the permission that the service needed.
	Operation string
	TeamID    string
	ProjectID string
	// Target is what the call was about, such as the name of a repository.
	Target string
	// Set for the steps of a provisioning run.
	PlanID, RunID, StepID string
	// Set for the actions of a work item. PolicyRevision is the one the caller
	// named.
	InstanceID, WorkItemID, ActionID string
	PolicyRevision                   int64
	Result                           string
	// Detail says why the call was refused. It is for administrators: the caller
	// doesn't learn it.
	Detail    string
	CreatedAt time.Time
}
