package domain

import "time"

// PolicyRevision is one immutable version of the authorization policy.
type PolicyRevision struct {
	Revision   int64
	PolicyJSON string
	SHA256     string
	CreatedBy  string
	Note       string
	CreatedAt  time.Time
}
