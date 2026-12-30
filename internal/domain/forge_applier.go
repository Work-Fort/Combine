package domain

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

// forgeApplyFinishTimeout is how long an apply may take to read back and record what
// it did, also when its caller is gone.
const forgeApplyFinishTimeout = 2 * time.Minute

// ForgeApplyOutcome is what is known about one operation.
type ForgeApplyOutcome string

// The outcomes.
const (
	// ForgeApplyPlanned means that it was not tried.
	ForgeApplyPlanned ForgeApplyOutcome = "PLANNED"
	// ForgeApplyApplied means that the change was read back from the forge.
	ForgeApplyApplied ForgeApplyOutcome = "APPLIED"
	// ForgeApplyFailed means that the forge certainly didn't make the change.
	ForgeApplyFailed ForgeApplyOutcome = "FAILED"
	// ForgeApplyUnknown means that the change may have been made. The repository
	// takes no other apply before ForgeApplier.Reconcile.
	ForgeApplyUnknown ForgeApplyOutcome = "UNKNOWN"
)

// ForgeApplyActor is who asks.
type ForgeApplyActor struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	AuthMethod string `json:"auth_method"`
}

// ForgeApplyRequest asks for a preview or an apply.
type ForgeApplyRequest struct {
	RepoID int64
	Mode   ForgeApplyMode
	// ExpectedDesiredRevision must be the newest desired revision.
	ExpectedDesiredRevision int64
	// PlanToken is the one of the reviewed preview. Only APPLY needs and reads it.
	PlanToken string
	Actor     ForgeApplyActor
}

// ForgeApplyOperationResult is an operation and its outcome.
type ForgeApplyOperationResult struct {
	Operation ForgeApplyOperation `json:"operation"`
	Outcome   ForgeApplyOutcome   `json:"outcome"`
	Detail    string              `json:"detail,omitempty"`
}

// ForgeApplyResult is the answer to a request that wasn't refused.
type ForgeApplyResult struct {
	Mode       ForgeApplyMode
	Plan       ForgeApplyPlan
	PlanToken  string
	Operations []ForgeApplyOperationResult
	// Before is what the plan was made for.
	Before ForgeLiveState
	// After is what the forge said after the writes. It is nil for a preview and if
	// it could not be read, and never calculated.
	After *ForgeLiveState
}

// ForgeApplyPending is a record of writes that may have been made. It is stored
// before the first write, so that it is still there after a crash.
type ForgeApplyPending struct {
	RepoID     int64
	Plan       ForgeApplyPlan
	PlanToken  string
	Actor      ForgeApplyActor
	Operations []ForgeApplyOperationResult
	StartedAt  time.Time
}

// ForgeApplyEvent is the kind of a ForgeApplyAudit.
type ForgeApplyEvent string

// The audit events.
const (
	ForgeApplyAuditRefused    ForgeApplyEvent = "refused"
	ForgeApplyAuditPreviewed  ForgeApplyEvent = "previewed"
	ForgeApplyAuditStarted    ForgeApplyEvent = "started"
	ForgeApplyAuditCompleted  ForgeApplyEvent = "completed"
	ForgeApplyAuditIncomplete ForgeApplyEvent = "incomplete"
	ForgeApplyAuditReconciled ForgeApplyEvent = "reconciled"
)

// ForgeApplyAudit is one entry of the audit trail.
type ForgeApplyAudit struct {
	Event ForgeApplyEvent
	// Reason is set if Event is refused.
	Reason           ForgeApplyRefusal
	RepoID           int64
	Actor            ForgeApplyActor
	Mode             ForgeApplyMode
	ExpectedRevision int64
	// PlanToken is the one of the plan, or the one of the request if there is none.
	PlanToken string
	// Binding is nil if there was no plan.
	Binding         *ForgeApplyBinding
	LockoutOverride string
	Operations      []ForgeApplyOperationResult
	Detail          string
	At              time.Time
}

// ForgeApplySource has what Combine wants now. It reads it anew for every call.
type ForgeApplySource interface {
	ForgeApplyInputs(ctx context.Context, repoID int64) (*ForgeApplyInputs, error)
}

// ForgeApplyJournal keeps the writes of a repository apart and remembers them.
type ForgeApplyJournal interface {
	// LockForgeApply waits until nobody else, in any process, applies to the
	// repository.
	LockForgeApply(ctx context.Context, repoID int64) (unlock func(), err error)
	// PendingForgeApply returns ErrNotFound if there is none.
	PendingForgeApply(ctx context.Context, repoID int64) (*ForgeApplyPending, error)
	// SavePendingForgeApply stores p durably, in place of an older one.
	SavePendingForgeApply(ctx context.Context, p ForgeApplyPending) error
	ClearPendingForgeApply(ctx context.Context, repoID int64) error
}

// ForgeApplyAuditor is the audit trail.
type ForgeApplyAuditor interface {
	AuditForgeApply(ctx context.Context, a ForgeApplyAudit) error
}

// ForgeApplier previews and applies desired settings, and refuses if in doubt.
type ForgeApplier struct {
	forge   ForgeSettingsWriter
	source  ForgeApplySource
	journal ForgeApplyJournal
	audit   ForgeApplyAuditor
}

// NewForgeApplier returns an applier.
func NewForgeApplier(forge ForgeSettingsWriter, source ForgeApplySource, journal ForgeApplyJournal, audit ForgeApplyAuditor) *ForgeApplier {
	return &ForgeApplier{forge: forge, source: source, journal: journal, audit: audit}
}

// Apply previews or applies. A refusal is a ForgeApplyRefusedError without a result.
// If an operation wasn't applied, the error matches ErrForgeApplyIncomplete and the
// result says what is known.
func (a *ForgeApplier) Apply(ctx context.Context, req ForgeApplyRequest) (*ForgeApplyResult, error) {
	entry := ForgeApplyAudit{RepoID: req.RepoID, Actor: req.Actor, Mode: req.Mode, ExpectedRevision: req.ExpectedDesiredRevision, PlanToken: req.PlanToken}
	res, err := a.apply(ctx, req, &entry)
	return res, a.auditRefusal(ctx, entry, err)
}

// auditRefusal records err if it is a refusal, also if the caller is gone.
func (a *ForgeApplier) auditRefusal(ctx context.Context, entry ForgeApplyAudit, err error) error {
	var refused *ForgeApplyRefusedError
	if !errors.As(err, &refused) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgeApplyFinishTimeout)
	defer cancel()
	entry.Event, entry.Reason, entry.Detail = ForgeApplyAuditRefused, refused.Reason, refused.Detail
	if aerr := a.record(ctx, entry); aerr != nil {
		return errors.Join(err, aerr)
	}
	return err
}

func (a *ForgeApplier) record(ctx context.Context, entry ForgeApplyAudit) error {
	entry.At = time.Now().UTC()
	entry.Operations = slices.Clone(entry.Operations)
	if err := a.audit.AuditForgeApply(ctx, entry); err != nil {
		return fmt.Errorf("audit forge apply: %w", err)
	}
	return nil
}

func (a *ForgeApplier) apply(ctx context.Context, req ForgeApplyRequest, entry *ForgeApplyAudit) (*ForgeApplyResult, error) {
	writes := req.Mode == ForgeApplyApply
	switch {
	case !writes && req.Mode != ForgeApplyPreview:
		return nil, refuseApply(ForgeApplyRefusedMode, "mode %q is not %s or %s", req.Mode, ForgeApplyPreview, ForgeApplyApply)
	case req.RepoID <= 0:
		return nil, refuseApply(ForgeApplyRefusedRequest, "a repository is required")
	case req.ExpectedDesiredRevision <= 0:
		return nil, refuseApply(ForgeApplyRefusedRevision, "the expected desired revision must be positive")
	case writes && req.PlanToken == "":
		return nil, refuseApply(ForgeApplyRefusedRequest, "the token of a reviewed plan is required")
	}
	if writes {
		unlock, err := a.journal.LockForgeApply(ctx, req.RepoID)
		if err != nil {
			return nil, refuseApply(ForgeApplyRefusedUnavailable, "lock the repository: %w", err)
		}
		defer unlock()
		switch _, err := a.journal.PendingForgeApply(ctx, req.RepoID); {
		case err == nil:
			return nil, refuseApply(ForgeApplyRefusedUnreconciled, "earlier writes to the forge must be reconciled first")
		case !errors.Is(err, ErrNotFound):
			return nil, refuseApply(ForgeApplyRefusedUnavailable, "look for earlier writes: %w", err)
		}
	}

	in, err := a.source.ForgeApplyInputs(ctx, req.RepoID)
	if err != nil {
		return nil, refuseApply(ForgeApplyRefusedUnavailable, "read the desired settings: %w", err)
	}
	switch {
	case in.RepoID != req.RepoID:
		return nil, refuseApply(ForgeApplyRefusedUnavailable, "the desired settings are for repository %d", in.RepoID)
	case in.Revision != req.ExpectedDesiredRevision:
		return nil, refuseApply(ForgeApplyRefusedRevision, "the desired revision is %d, not %d", in.Revision, req.ExpectedDesiredRevision)
	case writes && !in.WritesEnabled:
		return nil, refuseApply(ForgeApplyRefusedDisabled, "applying is not enabled for this server and repository")
	}
	live, err := a.forge.ReadForgeLive(ctx, in.Upstream)
	if err != nil {
		return nil, refuseApply(ForgeApplyRefusedUnreadable, "read the forge: %w", err)
	}
	plan, err := PlanForgeApply(*in, *live, a.forge.Capabilities())
	if err != nil {
		return nil, err
	}
	token, err := plan.Token()
	if err != nil {
		return nil, err
	}
	entry.Binding, entry.LockoutOverride = &plan.Binding, plan.LockoutOverride
	if writes && token != req.PlanToken {
		return nil, refuseApply(ForgeApplyRefusedDrift, "the forge, the desired settings or their approval changed since the plan was reviewed")
	}
	entry.PlanToken = token
	res := &ForgeApplyResult{Mode: req.Mode, Plan: *plan, PlanToken: token, Before: *live, Operations: make([]ForgeApplyOperationResult, len(plan.Operations))}
	for i, op := range plan.Operations {
		res.Operations[i] = ForgeApplyOperationResult{Operation: op, Outcome: ForgeApplyPlanned}
	}
	entry.Operations = res.Operations
	if !writes {
		entry.Event = ForgeApplyAuditPreviewed
		if err := a.record(ctx, *entry); err != nil {
			return nil, err
		}
		return res, nil
	}
	return a.write(ctx, req, *entry, res)
}

// write makes the changes of res, one after the other until one isn't confirmed.
func (a *ForgeApplier) write(ctx context.Context, req ForgeApplyRequest, entry ForgeApplyAudit, res *ForgeApplyResult) (*ForgeApplyResult, error) {
	entry.Event = ForgeApplyAuditStarted
	if err := a.record(ctx, entry); err != nil {
		return nil, refuseApply(ForgeApplyRefusedUnavailable, "%w", err)
	}
	pending := ForgeApplyPending{RepoID: req.RepoID, Plan: res.Plan, PlanToken: res.PlanToken, Actor: req.Actor, StartedAt: time.Now().UTC()}
	pending.Operations = slices.Clone(res.Operations)
	for i := range pending.Operations {
		pending.Operations[i].Outcome = ForgeApplyUnknown
	}
	if len(res.Operations) > 0 {
		if err := a.journal.SavePendingForgeApply(ctx, pending); err != nil {
			return nil, refuseApply(ForgeApplyRefusedUnavailable, "record the writes before making them: %w", err)
		}
	}
	for i := range res.Operations {
		r := &res.Operations[i]
		if err := ctx.Err(); err != nil {
			r.Detail = err.Error()
			break
		}
		err := a.forge.WriteForgeOperation(ctx, res.Plan.Binding.Upstream, r.Operation)
		if err == nil {
			r.Outcome = ForgeApplyApplied // as far as the forge says; the readback decides
			continue
		}
		r.Outcome, r.Detail = ForgeApplyUnknown, err.Error()
		if errors.Is(err, ErrForgeWriteRejected) {
			r.Outcome = ForgeApplyFailed
		}
		break
	}

	// What was written must be recorded, also if the caller is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgeApplyFinishTimeout)
	defer cancel()
	after, readErr := a.readSame(ctx, res.Plan.Binding.Upstream)
	res.After = after
	complete, ambiguous := true, false
	for i := range res.Operations {
		r := &res.Operations[i]
		if r.Outcome == ForgeApplyApplied {
			switch {
			case readErr != nil:
				r.Outcome, r.Detail = ForgeApplyUnknown, "the forge accepted the change, but it could not be read back: "+readErr.Error()
			case !operationInEffect(r.Operation, *after):
				r.Outcome, r.Detail = ForgeApplyUnknown, "the forge accepted the change, but doesn't show exactly that"
			}
		}
		complete = complete && r.Outcome == ForgeApplyApplied
		ambiguous = ambiguous || r.Outcome == ForgeApplyUnknown
	}
	var errs []error
	entry.Event, entry.Operations = ForgeApplyAuditCompleted, res.Operations
	if !complete {
		entry.Event = ForgeApplyAuditIncomplete
		errs = append(errs, ErrForgeApplyIncomplete)
	}
	if readErr != nil {
		entry.Detail = "read back: " + readErr.Error()
	}
	auditErr := a.record(ctx, entry)
	errs = append(errs, auditErr)
	// Without an audit entry the record stays, and reconciling writes one.
	switch {
	case len(res.Operations) == 0:
	case ambiguous || auditErr != nil:
		pending.Operations = slices.Clone(res.Operations)
		errs = append(errs, a.journal.SavePendingForgeApply(ctx, pending))
	default:
		errs = append(errs, a.journal.ClearPendingForgeApply(ctx, req.RepoID))
	}
	return res, errors.Join(errs...)
}

// readSame reads the forge and checks that it is still the same repository.
func (a *ForgeApplier) readSame(ctx context.Context, want ForgeUpstreamIdentity) (*ForgeLiveState, error) {
	live, err := a.forge.ReadForgeLive(ctx, want.Ref)
	if err != nil {
		return nil, err
	}
	if live.Upstream != want {
		return nil, fmt.Errorf("%s is another repository now", want.Ref)
	}
	return live, nil
}

// ForgeReconcileRequest asks to find out what happened to unconfirmed writes.
type ForgeReconcileRequest struct {
	RepoID int64
	Actor  ForgeApplyActor
	// AcceptFingerprint, if set, is the live state that somebody has reviewed and
	// accepts as it is, although it shows neither that a write was made nor that it
	// wasn't.
	AcceptFingerprint string
}

// ForgeReconcileResult says what is known now. Live is the state that it is based on.
type ForgeReconcileResult struct {
	Operations      []ForgeApplyOperationResult
	Live            ForgeLiveState
	LiveFingerprint string
	// Resolved means that the repository takes another apply. That one needs a
	// preview of its own.
	Resolved bool
}

// Reconcile compares unconfirmed writes with the forge. It never writes to the forge.
// The result is not Resolved if that leaves an operation unknown and the live state
// wasn't accepted.
func (a *ForgeApplier) Reconcile(ctx context.Context, req ForgeReconcileRequest) (*ForgeReconcileResult, error) {
	entry := ForgeApplyAudit{RepoID: req.RepoID, Actor: req.Actor}
	res, err := a.reconcile(ctx, req, &entry)
	return res, a.auditRefusal(ctx, entry, err)
}

func (a *ForgeApplier) reconcile(ctx context.Context, req ForgeReconcileRequest, entry *ForgeApplyAudit) (*ForgeReconcileResult, error) {
	unlock, err := a.journal.LockForgeApply(ctx, req.RepoID)
	if err != nil {
		return nil, refuseApply(ForgeApplyRefusedUnavailable, "lock the repository: %w", err)
	}
	defer unlock()
	pending, err := a.journal.PendingForgeApply(ctx, req.RepoID)
	if errors.Is(err, ErrNotFound) {
		return nil, refuseApply(ForgeApplyRefusedRequest, "there is nothing to reconcile: %w", err)
	}
	if err != nil {
		return nil, refuseApply(ForgeApplyRefusedUnavailable, "look for earlier writes: %w", err)
	}
	entry.PlanToken, entry.Binding, entry.LockoutOverride = pending.PlanToken, &pending.Plan.Binding, pending.Plan.LockoutOverride
	entry.ExpectedRevision = pending.Plan.Binding.DesiredRevision
	live, err := a.readSame(ctx, pending.Plan.Binding.Upstream)
	if err != nil {
		return nil, refuseApply(ForgeApplyRefusedUnreadable, "read the forge: %w", err)
	}
	fingerprint, err := live.Fingerprint()
	if err != nil {
		return nil, err
	}
	if req.AcceptFingerprint != "" && req.AcceptFingerprint != fingerprint {
		return nil, refuseApply(ForgeApplyRefusedDrift, "the forge changed since its state was reviewed")
	}
	res := &ForgeReconcileResult{Operations: slices.Clone(pending.Operations), Live: *live, LiveFingerprint: fingerprint, Resolved: true}
	var unclear []string
	for i := range res.Operations {
		r := &res.Operations[i]
		if r.Outcome != ForgeApplyUnknown {
			continue
		}
		switch {
		case operationInEffect(r.Operation, *live):
			r.Outcome, r.Detail = ForgeApplyApplied, "found on the forge"
		case operationNotMade(r.Operation, *live):
			r.Outcome, r.Detail = ForgeApplyFailed, "not found on the forge"
		default:
			unclear = append(unclear, string(r.Operation.Kind)+" "+r.Operation.RuleName)
		}
	}
	entry.Event, entry.Operations = ForgeApplyAuditReconciled, res.Operations
	if len(unclear) > 0 {
		res.Resolved = req.AcceptFingerprint != ""
		entry.Detail = "still unknown: " + strings.Join(unclear, ", ")
		if res.Resolved {
			entry.Detail += "; live state " + fingerprint + " accepted"
		}
	}
	if err := a.record(ctx, *entry); err != nil {
		return nil, err
	}
	if !res.Resolved {
		return res, nil
	}
	if err := a.journal.ClearPendingForgeApply(ctx, req.RepoID); err != nil {
		return nil, err
	}
	return res, nil
}

func liveRuleByID(live ForgeLiveState, id string) *ForgeLiveRule {
	if i := slices.IndexFunc(live.Rules, func(l ForgeLiveRule) bool { return l.ID == id }); i >= 0 {
		l := canonicalLiveRule(live.Rules[i])
		return &l
	}
	return nil
}

func ownRulesNamed(live ForgeLiveState, name string) (out []ForgeLiveRule) {
	for _, l := range live.Rules {
		if l.Rule.Name == name && l.Ownership == ForgeRuleRepoOwned {
			out = append(out, canonicalLiveRule(l))
		}
	}
	return out
}

func rulesUnknown(live ForgeLiveState) bool {
	return slices.Contains(live.Unknown, ForgeBranchRulesField)
}

// operationInEffect reports whether live shows op, with everything that op doesn't
// set as it was.
func operationInEffect(op ForgeApplyOperation, live ForgeLiveState) bool {
	if op.Kind == ForgeApplyUpdateSettings {
		got := canonicalSettings(live.Settings)
		return reflect.DeepEqual(got, canonicalSettings(mergeSettings(*op.BeforeSettings, *op.Settings))) &&
			slices.Equal(canonicalOpaque(live.OpaqueSettings), canonicalOpaque(op.BeforeOpaqueSettings))
	}
	if rulesUnknown(live) {
		return false
	}
	switch op.Kind {
	case ForgeApplyCreateRule:
		found := ownRulesNamed(live, op.RuleName)
		return len(found) == 1 && len(lossyParts(found[0])) == 0 &&
			len(setFields(ruleValues(op.Rule), ruleValues(&found[0].Rule))) == 0
	case ForgeApplyUpdateRule:
		got := liveRuleByID(live, op.RuleID)
		if got == nil {
			return false
		}
		want := canonicalLiveRule(*op.BeforeRule)
		want.Rule, want.Version = canonicalRule(mergeRule(want.Rule, *op.Rule)), got.Version
		return reflect.DeepEqual(*got, want)
	case ForgeApplyDeleteRule:
		return liveRuleByID(live, op.RuleID) == nil
	}
	return false
}

// operationNotMade reports whether live shows what op was to change as it was.
func operationNotMade(op ForgeApplyOperation, live ForgeLiveState) bool {
	if op.Kind == ForgeApplyUpdateSettings {
		return reflect.DeepEqual(pickSettings(canonicalSettings(live.Settings), op.Fields), pickSettings(canonicalSettings(*op.BeforeSettings), op.Fields))
	}
	if rulesUnknown(live) {
		return false
	}
	if op.Kind == ForgeApplyCreateRule {
		return len(ownRulesNamed(live, op.RuleName)) == 0
	}
	got := liveRuleByID(live, op.RuleID)
	return got != nil && reflect.DeepEqual(*got, canonicalLiveRule(*op.BeforeRule))
}
