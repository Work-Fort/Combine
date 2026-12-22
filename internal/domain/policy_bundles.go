package domain

import (
	"context"
	"time"
)

// PolicyBundles is the local copy of Hive's shared permission bundles and
// central assignments, and the state of its sync.
type PolicyBundles struct {
	// Data is the workfort.policy.v1 ListBundlesResponse as Hive sent it. It is
	// empty if none was ever fetched.
	Data string
	// CheckedAt is when Hive last confirmed Data. It is zero if it never did.
	CheckedAt time.Time
	// LastAttemptAt and LastError describe the latest attempt. LastError is
	// empty when it succeeded.
	LastAttemptAt time.Time
	LastError     string
}

// PolicyBundleStore persists the copy of Hive's bundles. Git hooks read it from
// their own process.
type PolicyBundleStore interface {
	GetPolicyBundles(ctx context.Context) (*PolicyBundles, error)
	// ReplacePolicyBundles atomically replaces the data and last check.
	ReplacePolicyBundles(ctx context.Context, data string, at time.Time) error
	// RecordPolicyBundlesFailure leaves the data and the last check untouched.
	RecordPolicyBundlesFailure(ctx context.Context, reason string, at time.Time) error
}
