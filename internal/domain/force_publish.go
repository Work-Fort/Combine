package domain

import "time"

// Outcomes of a force-publish.
const (
	// ForcePublishPending means the push was started and its outcome was never recorded.
	ForcePublishPending = "pending"
	ForcePublishPushed  = "pushed"
	// ForcePublishRejected means the upstream refused the push and is unchanged.
	ForcePublishRejected = "rejected"
	// ForcePublishError means the push failed and the upstream's state is unknown.
	ForcePublishError = "error"
	// ForcePublishDeleted means an unpublish deleted the upstream branch.
	ForcePublishDeleted = "deleted"
)

// ForcePublish is the audit record of one force-publish to an upstream.
// An unpublish (deleting an upstream branch) is recorded the same way, with an
// empty Branch and NewSHA; OldSHA is the commit the deleted branch was at.
type ForcePublish struct {
	ID             string
	ActorID        string
	ActorName      string
	Repo           string
	UpstreamURL    string
	Branch         string
	UpstreamBranch string
	OldSHA         string
	NewSHA         string
	Result         string
	StartedAt      time.Time
	FinishedAt     time.Time
}
