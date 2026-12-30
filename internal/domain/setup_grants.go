package domain

import (
	"context"
	"errors"
	"time"
)

// setupOperations are all the operations that an administrator can opt in to for
// newly created teams (workfort/common/v1/delegation_opt_in.proto), by the
// permission that a policy would have to give for them. None implies another, and
// the ones about work items are never part of it.
var setupOperations = []struct{ capability, name string }{
	{CapDelegateRepoPreview, "combine:delegate:repo-preview"},
	{CapDelegateRepoCreate, "combine:delegate:repo-create"},
	{CapDelegateWebhookCreate, "combine:delegate:webhook-create"},
	{CapDelegateRepoConditionalDelete, "combine:delegate:repo-conditional-delete"},
	{CapDelegateWebhookConditionalDelete, "combine:delegate:webhook-conditional-delete"},
	{CapDelegateImportStart, "combine:delegate:import-start"},
	{CapDelegateImportStatus, "combine:delegate:import-status"},
	{CapDelegateImportCancel, "combine:delegate:import-cancel"},
	{CapDelegateImportResume, "combine:delegate:import-resume"},
}

// SetupOperations returns the names of the operations that can be opted in to.
func SetupOperations() []string {
	out := make([]string, len(setupOperations))
	for i, op := range setupOperations {
		out[i] = op.name
	}
	return out
}

// SetupOperation returns the name of the operation that needs a capability, or
// false if nobody can opt in to it.
func SetupOperation(capability string) (string, bool) {
	for _, op := range setupOperations {
		if op.capability == capability {
			return op.name, true
		}
	}
	return "", false
}

// TeamHistoryTip is a point in the order in which Hive created its teams, with the
// digest of everything up to it.
type TeamHistoryTip struct {
	// Epoch names the database that the history belongs to. Compare it for equality
	// only.
	Epoch string
	// Seq is the number of the last team ever created. 0 is valid: there was none.
	Seq uint64
	// Digest is the one at Seq.
	Digest string
}

// TeamSnapshot is an answer that Hive gave just now, never a stored copy.
type TeamSnapshot struct {
	Teams []Team
	// Tip is nil if Hive didn't send all of it. Then nothing is proven.
	Tip *TeamHistoryTip
}

// TeamHistoryCheckpoint is the digest of Hive's history at one number.
type TeamHistoryCheckpoint struct {
	// Tip is the one of the moment when Hive answered.
	Tip    TeamHistoryTip
	Seq    uint64
	Digest string
}

// TeamHistory asks Hive in which order it created its teams.
type TeamHistory interface {
	// FreshTeams reads the whole directory from Hive now. The stored copy has it
	// afterwards.
	FreshTeams(ctx context.Context) (*TeamSnapshot, error)
	// TeamCheckpoint reads the digest at seq, also if that team was deleted.
	TeamCheckpoint(ctx context.Context, seq uint64) (*TeamHistoryCheckpoint, error)
}

// SetupGrantRuleState says whether a rule issues grants.
type SetupGrantRuleState string

// States of a rule. Only an enabled one issues grants; those that were issued work
// in every state.
const (
	SetupRuleEnabled  SetupGrantRuleState = "enabled"
	SetupRuleDisabled SetupGrantRuleState = "disabled"
	// SetupRuleSuspended is for a rule that Combine turned off, because Hive's
	// history isn't the one of the cutoff any more.
	SetupRuleSuspended SetupGrantRuleState = "suspended"
)

// SetupSuspension says why a rule was suspended.
type SetupSuspension string

// Reasons for a suspension.
const (
	SetupEpochChanged     SetupSuspension = "epoch_changed"
	SetupHistoryRegressed SetupSuspension = "history_regressed"
	SetupHistoryMismatch  SetupSuspension = "history_mismatch"
)

// SetupGrantActor is an administrator who changed something here.
type SetupGrantActor struct{ Subject, Username, Kind string }

// SetupGrantRule is the opt-in for one operation of one service.
type SetupGrantRule struct {
	// ServicePrincipal is the ID of the service, exactly.
	ServicePrincipal string
	// Operation is one of SetupOperations.
	Operation string
	State     SetupGrantRuleState
	// Cutoff is where Hive's history was at the opt-in. Only later teams count.
	Cutoff TeamHistoryTip
	// Observed is the newest point of the history that was seen since then. It is only
	// for administrators and the log: the contract compares what one call has read.
	Observed   TeamHistoryTip
	Suspension SetupSuspension
	// Revision is the one of all rules that last changed this one.
	Revision int64
	// UpdatedBy is empty if Combine suspended the rule.
	UpdatedBy SetupGrantActor
	UpdatedAt time.Time
	// ActiveGrants counts the active grants. Saving a rule ignores it.
	ActiveGrants uint32
}

// SetupGrant is a permission that a rule issued for one team. Its identity is the
// service, the operation and the team. Once revoked it stays so.
type SetupGrant struct {
	ServicePrincipal, Operation, TeamID string
	Revoked                             bool
	// RuleRevision is the revision of the rule that issued it.
	RuleRevision int64
	IssuedAt     time.Time
	// RevokedAt and RevokedBy are only set once it is revoked.
	RevokedAt time.Time
	RevokedBy SetupGrantActor
}

// ErrSetupGrantExists means that a grant was issued before.
var ErrSetupGrantExists = errors.New("the setup grant exists")

// SetupGrantFilter selects grants. Empty fields match everything.
type SetupGrantFilter struct {
	ServicePrincipal string
	Operations       []string
	TeamIDs          []string
	IncludeRevoked   bool
	// After continues behind this grant, by service, operation and team.
	After *SetupGrant
	// Limit is ignored if it is 0.
	Limit int
}

// SetupGrantCall is the answer to a change, kept for when it is repeated.
type SetupGrantCall struct {
	// AdminID and Key identify the call.
	AdminID, Key string
	RequestHash  string
	Response     []byte
	CreatedAt    time.Time
}

// SetupGrantEvent records a change of rules or a revocation.
type SetupGrantEvent struct {
	At time.Time
	// Actor is empty for a suspension.
	Actor SetupGrantActor
	// Action is "enable", "disable", "suspend", "revoke" or "bulk-revoke".
	Action           string
	ServicePrincipal string
	Operations       []string
	// TeamIDs is empty for a change of rules, and for a revocation in all teams.
	TeamIDs []string
	Note    string
	// Detail is the reason of a suspension, or how many grants were revoked.
	Detail string
	// Revision is the one of the rules after the event.
	Revision int64
}

// SetupGrantStore persists the opt-in rules and the grants they issued. They are
// apart from the policy, and neither changes the other. Whatever writes here first
// calls LockSetupGrants in the same transaction.
type SetupGrantStore interface {
	// LockSetupGrants makes other writers wait until the transaction ends, and
	// returns the revision of the rules.
	LockSetupGrants(ctx context.Context) (int64, error)
	SetSetupGrantRevision(ctx context.Context, revision int64) error

	// ListSetupGrantRules returns all rules by service and operation.
	ListSetupGrantRules(ctx context.Context) ([]*SetupGrantRule, error)
	// GetSetupGrantRule returns ErrNotFound if there never was one.
	GetSetupGrantRule(ctx context.Context, service, operation string) (*SetupGrantRule, error)
	SaveSetupGrantRule(ctx context.Context, r *SetupGrantRule) error

	// GetSetupGrant returns ErrNotFound if none was issued.
	GetSetupGrant(ctx context.Context, service, operation, teamID string) (*SetupGrant, error)
	// CreateSetupGrant returns ErrSetupGrantExists if there is one, also if it is
	// revoked.
	CreateSetupGrant(ctx context.Context, g *SetupGrant) error
	ListSetupGrants(ctx context.Context, f SetupGrantFilter) ([]*SetupGrant, error)
	// RevokeSetupGrants revokes the active grants that match and returns how many.
	RevokeSetupGrants(ctx context.Context, f SetupGrantFilter, by SetupGrantActor, at time.Time) (int64, error)

	// GetSetupGrantCall returns ErrNotFound if the key wasn't used.
	GetSetupGrantCall(ctx context.Context, adminID, key string) (*SetupGrantCall, error)
	CreateSetupGrantCall(ctx context.Context, c *SetupGrantCall) error

	CreateSetupGrantEvent(ctx context.Context, e *SetupGrantEvent) error
	// ListSetupGrantEvents returns the latest ones first.
	ListSetupGrantEvents(ctx context.Context, limit int) ([]*SetupGrantEvent, error)
}
