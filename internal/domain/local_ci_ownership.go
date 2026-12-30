package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// This file has the rules for running a repository's CI in Combine: who owns it, which
// event is which, what an attempt may write, and when required checks have passed.
// Nothing here has side effects, and nothing in the server uses it yet.

// CIOwner says who runs the CI of a repository. In the two states in between, nobody
// starts anything.
type CIOwner string

// The owners. External is the forge that the repository is connected to, such as GitHub.
const (
	CIOwnerExternal   CIOwner = "external"
	CIOwnerToLocal    CIOwner = "to_local"
	CIOwnerLocal      CIOwner = "local"
	CIOwnerToExternal CIOwner = "to_external"
)

// CIOwnership is the state of a repository. NewCIOwnership makes the first one, and only
// its methods make the next.
type CIOwnership struct {
	// HasExternalRemote is false for a repository that was never connected to a forge.
	// Its CI is always local.
	HasExternalRemote bool
	Owner             CIOwner
	// OwnerEpoch grows with each change of Owner. It fences writes, and is never part of
	// the identity of an event. Zero isn't valid.
	OwnerEpoch uint64
}

var (
	// ErrCIOwnershipInvalid is returned for a state that can't exist.
	ErrCIOwnershipInvalid = errors.New("invalid CI ownership")
	// ErrCITransition is returned for a change that the current owner doesn't allow.
	ErrCITransition = errors.New("CI ownership can't change like that")
	// ErrCINotVerified is returned if a condition of a change isn't known to be met.
	ErrCINotVerified = errors.New("CI ownership can't change yet")
	// ErrCIEventInvalid is returned for an event that can't be identified.
	ErrCIEventInvalid = errors.New("invalid CI event")
)

// NewCIOwnership returns the first state of a repository. Without a remote there is
// nothing to switch off, so it starts as local.
func NewCIOwnership(hasExternalRemote bool) CIOwnership {
	o := CIOwnership{HasExternalRemote: hasExternalRemote, Owner: CIOwnerLocal, OwnerEpoch: 1}
	if hasExternalRemote {
		o.Owner = CIOwnerExternal
	}
	return o
}

// Validate reports a state that can't exist.
func (o CIOwnership) Validate() error {
	switch o.Owner {
	case CIOwnerLocal:
	case CIOwnerExternal, CIOwnerToLocal, CIOwnerToExternal:
		if !o.HasExternalRemote {
			return fmt.Errorf("%w: owner %q without a remote", ErrCIOwnershipInvalid, o.Owner)
		}
	default:
		return fmt.Errorf("%w: unknown owner %q", ErrCIOwnershipInvalid, o.Owner)
	}
	if o.OwnerEpoch == 0 {
		return fmt.Errorf("%w: no epoch", ErrCIOwnershipInvalid)
	}
	return nil
}

// CIRemoteState is what the forge said about its own CI.
type CIRemoteState string

// The states of the forge's CI. The zero value is unknown and allows no change.
const (
	CIRemoteUnknown  CIRemoteState = ""
	CIRemoteEnabled  CIRemoteState = "enabled"
	CIRemoteDisabled CIRemoteState = "disabled"
)

// BeginLocal starts the move from the forge to Combine.
func (o CIOwnership) BeginLocal() (CIOwnership, error) {
	return o.change(CIOwnerExternal, CIOwnerToLocal)
}

// CompleteLocal ends the move to Combine. The forge must have said that its CI is off, and
// then that it has no run that is queued or going. remoteRunsEnded is false if that isn't
// known.
func (o CIOwnership) CompleteLocal(remote CIRemoteState, remoteRunsEnded bool) (CIOwnership, error) {
	next, err := o.change(CIOwnerToLocal, CIOwnerLocal)
	switch {
	case err != nil:
		return o, err
	case remote != CIRemoteDisabled:
		return o, fmt.Errorf("%w: the forge's CI isn't known to be off", ErrCINotVerified)
	case !remoteRunsEnded:
		return o, fmt.Errorf("%w: the forge may still have runs", ErrCINotVerified)
	}
	return next, nil
}

// CancelLocal gives CI back to the forge after a move to Combine failed or was cancelled.
// It needs no check, because Combine has started nothing. If the forge's CI was already
// switched off, the caller has to switch it on again.
func (o CIOwnership) CancelLocal() (CIOwnership, error) {
	return o.change(CIOwnerToLocal, CIOwnerExternal)
}

// BeginExternal starts the move from Combine to the forge. From here on, local attempts
// can end but can't publish.
func (o CIOwnership) BeginExternal() (CIOwnership, error) {
	return o.change(CIOwnerLocal, CIOwnerToExternal)
}

// CompleteExternal ends the move to the forge. All local runs must have ended, and the
// forge must have said that its CI is on.
func (o CIOwnership) CompleteExternal(remote CIRemoteState, localRunsEnded bool) (CIOwnership, error) {
	next, err := o.change(CIOwnerToExternal, CIOwnerExternal)
	switch {
	case err != nil:
		return o, err
	case !localRunsEnded:
		return o, fmt.Errorf("%w: there may still be local runs", ErrCINotVerified)
	case remote != CIRemoteEnabled:
		return o, fmt.Errorf("%w: the forge's CI isn't known to be on", ErrCINotVerified)
	}
	return next, nil
}

// change returns the state unchanged if there is an error.
func (o CIOwnership) change(from, to CIOwner) (CIOwnership, error) {
	if err := o.Validate(); err != nil {
		return o, err
	}
	if !o.HasExternalRemote {
		return o, fmt.Errorf("%w: the repository has no remote", ErrCITransition)
	}
	if o.Owner != from {
		return o, fmt.Errorf("%w: from %q to %q", ErrCITransition, o.Owner, to)
	}
	if o.OwnerEpoch+1 == 0 {
		return o, fmt.Errorf("%w: no epoch is left", ErrCIOwnershipInvalid)
	}
	o.Owner = to
	o.OwnerEpoch++
	return o, nil
}

// CILogicalEventKey is what makes an event the same one, however often and from wherever
// it arrives. It has no source and no owner epoch on purpose: with them, an event that
// arrives again would run again. A run is a logical event and a workflow file.
type CILogicalEventKey struct {
	// RepoID is Combine's ID of the repository, which stays when it is renamed.
	RepoID int64
	Kind   WorkflowEventKind
	// Ref is the full name of the ref that was pushed, started or scheduled, such as
	// "refs/heads/main". For a pull request it is the target branch.
	Ref string
	// SHA is the full ID of the pushed commit, or of the head of the pull request. It is
	// not part of the identity of manual starts and schedules, because their ref may have
	// moved when they arrive again.
	SHA string
	// PullRequest and Activity are for pull requests only. "opened", "synchronize" and
	// no activity are the same for one head commit, because a sync can't always tell
	// them apart.
	PullRequest int64
	Activity    string
	// DispatchID is for manual starts only: the ID or nonce of the request.
	DispatchID string
	// Schedule and ScheduledAt are for schedules only: the cron expression, and the
	// minute when it was due, not when it was noticed.
	Schedule    string
	ScheduledAt time.Time
}

var ciCommitID = regexp.MustCompile(`\A(?:[0-9a-f]{40}|[0-9a-f]{64})\z`)

// LogicalEventID returns the canonical ID of the event. Fields that don't belong to the
// kind are ignored. An event that lacks one that does is an error, because its ID could be
// that of another event.
func (k CILogicalEventKey) LogicalEventID() (string, error) {
	invalid := func(what string) (string, error) {
		return "", fmt.Errorf("%w: %s event: %s", ErrCIEventInvalid, k.Kind, what)
	}
	if k.RepoID <= 0 {
		return invalid("no repository")
	}
	prefixes := []string{"refs/heads/"}
	switch k.Kind {
	case WorkflowEventTag:
		prefixes = []string{"refs/tags/"}
	case WorkflowEventManual:
		prefixes = append(prefixes, "refs/tags/")
	}
	if !hasNameAfter(k.Ref, prefixes) {
		return invalid("the ref isn't a full name of the right type")
	}
	fields := []string{"ci-event-v1", strconv.FormatInt(k.RepoID, 10), string(k.Kind), k.Ref}
	sha := strings.ToLower(k.SHA)
	switch k.Kind {
	case WorkflowEventPush, WorkflowEventTag, WorkflowEventPullRequest:
		if !ciCommitID.MatchString(sha) {
			return invalid("the commit isn't a full ID")
		}
		fields = append(fields, sha)
	}
	switch k.Kind {
	case WorkflowEventPush, WorkflowEventTag:
	case WorkflowEventPullRequest:
		if k.PullRequest <= 0 {
			return invalid("no pull request")
		}
		activity := k.Activity
		if activity == "" || activity == "opened" {
			activity = "synchronize"
		}
		fields = append(fields, strconv.FormatInt(k.PullRequest, 10), activity)
	case WorkflowEventManual:
		if k.DispatchID == "" {
			return invalid("no dispatch ID")
		}
		fields = append(fields, k.DispatchID)
	case WorkflowEventSchedule:
		cron := strings.Join(strings.Fields(k.Schedule), " ")
		if cron == "" || k.ScheduledAt.IsZero() {
			return invalid("no schedule or time")
		}
		fields = append(fields, cron, k.ScheduledAt.UTC().Truncate(time.Minute).Format(time.RFC3339))
	default:
		return invalid("it can't start a run")
	}
	// The length before each field keeps two lists from having the same bytes.
	h := sha256.New()
	for _, f := range fields {
		fmt.Fprintf(h, "%d:%s", len(f), f)
	}
	return "cie_" + hex.EncodeToString(h.Sum(nil)), nil
}

func hasNameAfter(ref string, prefixes []string) bool {
	for _, p := range prefixes {
		if name, ok := strings.CutPrefix(ref, p); ok && name != "" {
			return true
		}
	}
	return false
}

// CIEventSource is how Combine learned of an event.
type CIEventSource string

// The sources.
const (
	CIEventSourceWebhook CIEventSource = "webhook"
	CIEventSourceSync    CIEventSource = "sync"
	CIEventSourceLocal   CIEventSource = "local"
)

// CIEventDelivery is one arrival of an event. Several can have the same Event, and then
// only the first is planned.
type CIEventDelivery struct {
	Event CILogicalEventKey
	// Source and OwnerEpoch are for the record only.
	Source     CIEventSource
	OwnerEpoch uint64
}

// CIAttempt is one execution of a job. A retry is a new attempt of the same event.
type CIAttempt struct {
	// AttemptID is unique, also among the attempts of one event.
	AttemptID      string
	LogicalEventID string
	// AttemptEpoch is the OwnerEpoch when the attempt started.
	AttemptEpoch uint64
	// WriteCapable says that the job can publish: it has "contents: write",
	// "packages: write", or a credential for another destination.
	WriteCapable bool
	// UncertainExternalPublication says that the attempt may have published something
	// outside of Combine, and nobody knows whether it did. Reconciling clears it.
	UncertainExternalPublication bool
}

// CIFenceReason says why a write is refused.
type CIFenceReason string

// The reasons. The zero value means that the write is allowed.
const (
	CIFenceNone CIFenceReason = ""
	// CIFenceInvalid is an ownership or attempt that can't exist.
	CIFenceInvalid CIFenceReason = "invalid"
	// CIFenceNotOwner means that Combine doesn't own CI now.
	CIFenceNotOwner CIFenceReason = "not_owner"
	// CIFenceStaleEpoch means that the owner changed since the attempt started.
	CIFenceStaleEpoch CIFenceReason = "stale_epoch"
	// CIFenceUncertainPublication means that an attempt has to be reconciled first.
	CIFenceUncertainPublication CIFenceReason = "uncertain_publication"
)

// CIFenceDecision is the answer of EvaluateWriteFence.
type CIFenceDecision struct {
	Allowed bool
	Reason  CIFenceReason
	// ReconcileAttemptID is the attempt to reconcile, for CIFenceUncertainPublication.
	ReconcileAttemptID string
}

// EvaluateWriteFence says whether an attempt may write or publish now. prior has the
// earlier attempts of the same job for the same event. The caller has to check at each
// write, with the ownership as it is stored then, and before it starts a retry.
func EvaluateWriteFence(current CIOwnership, attempt CIAttempt, prior []CIAttempt) CIFenceDecision {
	switch {
	case current.Validate() != nil, attempt.AttemptID == "", attempt.LogicalEventID == "":
		return CIFenceDecision{Reason: CIFenceInvalid}
	case current.Owner != CIOwnerLocal:
		return CIFenceDecision{Reason: CIFenceNotOwner}
	case attempt.AttemptEpoch != current.OwnerEpoch:
		return CIFenceDecision{Reason: CIFenceStaleEpoch}
	}
	uncertain := func(a CIAttempt) bool { return a.WriteCapable && a.UncertainExternalPublication }
	for _, p := range prior {
		if uncertain(p) {
			return CIFenceDecision{Reason: CIFenceUncertainPublication, ReconcileAttemptID: p.AttemptID}
		}
	}
	if uncertain(attempt) { // It may not repeat its own write either.
		return CIFenceDecision{Reason: CIFenceUncertainPublication, ReconcileAttemptID: attempt.AttemptID}
	}
	return CIFenceDecision{Allowed: true}
}

// CICheckConclusion is the result of a check.
type CICheckConclusion string

// The conclusions. Only CICheckPassed lets a required check pass.
const (
	CICheckPassed  CICheckConclusion = "passed"
	CICheckFailed  CICheckConclusion = "failed"
	CICheckPending CICheckConclusion = "pending"
	// CICheckSkipped is a check that didn't run, for example because of a commit message.
	CICheckSkipped CICheckConclusion = "skipped"
	// CICheckUnsupported is a check that Combine can't run.
	CICheckUnsupported CICheckConclusion = "unsupported"
	// CICheckUnresolved is a check whose plan or result isn't known.
	CICheckUnresolved CICheckConclusion = "unresolved"
	// CICheckMissing is a required check without a result.
	CICheckMissing CICheckConclusion = "missing"
)

// CICheckResult is the result of one check for the commit in question.
type CICheckResult struct {
	Name       string
	Conclusion CICheckConclusion
	// SkipReason is that of WorkflowMatch. If it is set, the check counts as skipped,
	// whatever Conclusion says.
	SkipReason string
}

// CIRequiredChecks is the answer of EvaluateRequiredChecks.
type CIRequiredChecks struct {
	Passed bool
	// Blocking has the first result of each required check that didn't pass, in the order
	// of the required ones.
	Blocking []CICheckResult
}

// EvaluateRequiredChecks says whether every required check passed. A check that has
// several results needs all of them to pass, and names are compared exactly. An unknown
// conclusion counts as unresolved.
func EvaluateRequiredChecks(required []string, results []CICheckResult) CIRequiredChecks {
	blocking := map[string]CICheckResult{}
	found := map[string]bool{}
	for _, r := range results {
		found[r.Name] = true
		if r.SkipReason != "" {
			r.Conclusion = CICheckSkipped
		}
		switch r.Conclusion {
		case CICheckPassed:
			continue
		case CICheckFailed, CICheckPending, CICheckSkipped, CICheckUnsupported, CICheckUnresolved, CICheckMissing:
		default:
			r.Conclusion = CICheckUnresolved
		}
		if _, ok := blocking[r.Name]; !ok {
			blocking[r.Name] = r
		}
	}
	var out CIRequiredChecks
	seen := map[string]bool{}
	for _, name := range required {
		if seen[name] {
			continue
		}
		seen[name] = true
		if r, ok := blocking[name]; ok {
			out.Blocking = append(out.Blocking, r)
		} else if !found[name] {
			out.Blocking = append(out.Blocking, CICheckResult{Name: name, Conclusion: CICheckMissing})
		}
	}
	out.Passed = len(out.Blocking) == 0
	return out
}
