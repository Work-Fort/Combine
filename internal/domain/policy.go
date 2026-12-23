package domain

import "time"

// PolicyRevision is one immutable version of the authorization policy.
type PolicyRevision struct {
	Revision   int64
	PolicyJSON string // the document, in HuJSON
	SHA256     string
	CreatedBy  string
	Note       string
	CreatedAt  time.Time
	// RolledBackFrom is the revision whose content a rollback restored, or 0.
	RolledBackFrom int64
}
