package domain

import (
	"errors"
	"time"
)

// ErrSuperAdminRequired is returned when anyone but a super admin attempts a
// change reserved for super admins.
var ErrSuperAdminRequired = errors.New("change requires super admin")

// Outcomes of a change that the super admin audit trail records.
const (
	SuperAdminAuditApplied = "applied"
	SuperAdminAuditRefused = "refused"
)

// SuperAdminAudit records one change to the super admins, or one refused
// attempt to change the authorization policy.
type SuperAdminAudit struct {
	ID         string
	ActorID    string
	ActorName  string
	AuthMethod string
	// Action is the request that was made, e.g. "PUT /api/v1/policy".
	Action string
	Result string
	Detail string
	// PolicyRevision is the revision created by an applied change, or the one
	// that was active when an attempt was refused.
	PolicyRevision int64
	CreatedAt      time.Time
}
