package domain

import (
	"context"
	"time"
)

// WorkflowActionState is the state of a WorkflowAction.
type WorkflowActionState string

// The states of a WorkflowAction. Succeeded is final, and so is failed unless it is
// Retryable.
const (
	WorkflowActionPending WorkflowActionState = "pending"
	WorkflowActionRunning WorkflowActionState = "running"
	// WorkflowActionUnknown means that a write was sent, and that nobody knows yet
	// whether it happened.
	WorkflowActionUnknown   WorkflowActionState = "unknown"
	WorkflowActionSucceeded WorkflowActionState = "succeeded"
	WorkflowActionFailed    WorkflowActionState = "failed"
)

// WorkflowAction is a durable operation for a work item: a branch that is published,
// a pull request that is opened or changed, or a merge.
type WorkflowAction struct {
	ID string
	// ProvisioningKey is its replay key. The issuer tells people and agents apart.
	ProvisioningKey
	RequestHash string
	// Request is the whole request in ProtoJSON: who acts, the target and the exact
	// commit. It has no secrets.
	Request string
	// Caller is the service that asked, without its credential.
	Caller ImportCaller
	RepoID int64
	// GrantID is empty for a merge in Combine itself. Work is the queued use of it.
	GrantID, Work string

	State WorkflowActionState
	// ErrorCode is a workfort.common.v1.ProvisioningErrorCode. It is set with the
	// other two if it failed.
	ErrorCode               int32
	ErrorMessage, ErrorHead string
	Retryable               bool
	// SentAt is when the write was sent whose outcome isn't known yet, or zero.
	SentAt time.Time
	// BaseSHA is where the target branch was before a merge in Combine.
	BaseSHA string
	// Result is the answer in ProtoJSON, once it succeeded.
	Result               string
	CreatedAt, UpdatedAt time.Time
}

// Open reports whether it goes on by itself.
func (a *WorkflowAction) Open() bool {
	return a.State == WorkflowActionPending || a.State == WorkflowActionRunning || a.State == WorkflowActionUnknown
}

// WorkflowActionStore persists the actions of work items.
type WorkflowActionStore interface {
	// ReserveWorkflowAction stores a. It returns false and changes nothing if its key
	// is taken.
	ReserveWorkflowAction(ctx context.Context, a *WorkflowAction) (bool, error)
	// GetWorkflowAction and FindWorkflowAction return ErrNotFound if there is none.
	// They keep the row locked until the end of the transaction. Outside of one they
	// only read.
	GetWorkflowAction(ctx context.Context, id string) (*WorkflowAction, error)
	FindWorkflowAction(ctx context.Context, key ProvisioningKey) (*WorkflowAction, error)
	// SaveWorkflowAction writes everything that can change.
	SaveWorkflowAction(ctx context.Context, a *WorkflowAction) error
	// ListOpenWorkflowActions returns those that are Open, oldest first.
	ListOpenWorkflowActions(ctx context.Context) ([]*WorkflowAction, error)
}
