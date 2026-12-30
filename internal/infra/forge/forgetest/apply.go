package forgetest

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ApplyForge is a forge for the apply suite, in which a test can change things behind
// Combine's back and make requests fail.
type ApplyForge interface {
	domain.ForgeSettingsWriter
	// ChangeLive changes the state of a repository, but not its identity.
	ChangeLive(ref domain.ForgeRepoRef, change func(*domain.ForgeLiveState))
	// SetID makes it another repository with the same name.
	SetID(ref domain.ForgeRepoRef, id string)
	// FailRead makes one read fail, after n that work.
	FailRead(ref domain.ForgeRepoRef, n int, err error)
	// FailWrite makes one write fail, after n that work. applied says whether the
	// forge makes the change nevertheless. A nil err makes the forge claim success.
	FailWrite(ref domain.ForgeRepoRef, n int, applied bool, err error)
	// Writes counts the calls of WriteForgeOperation.
	Writes(ref domain.ForgeRepoRef) int
}

// ApplyHarness gives the apply suite its forges.
type ApplyHarness struct {
	// New returns a forge with one repository, in this state.
	New func(t *testing.T, live domain.ForgeLiveState) ApplyForge
	// Upstream is the identity of that repository.
	Upstream domain.ForgeUpstreamIdentity
}

// The rules of FixtureLive.
const (
	LiveTrunkID     = "10"
	LiveReleasesID  = "11"
	LiveInheritedID = "20"
)

// FixtureLive has the settings and rules of FixtureSettings and FixtureRules, parts
// that Combine can't express, and an inherited rule that it can't fully read.
func FixtureLive(upstream domain.ForgeUpstreamIdentity) domain.ForgeLiveState {
	rules := FixtureRules()
	return domain.ForgeLiveState{
		Upstream:       upstream,
		Settings:       FixtureSettings(),
		OpaqueSettings: []domain.ForgeOpaqueField{{Name: "has_wiki", Value: "true"}},
		Rules: []domain.ForgeLiveRule{
			{
				ID: LiveTrunkID, Ownership: domain.ForgeRuleRepoOwned, Version: "1", Rule: rules[0],
				Opaque: []domain.ForgeOpaqueField{{Name: "dismiss_stale_reviews", Value: "true"}},
			},
			{ID: LiveReleasesID, Ownership: domain.ForgeRuleRepoOwned, Version: "1", Rule: rules[1]},
			{
				ID: LiveInheritedID, Ownership: domain.ForgeRuleInherited, Source: "acme", Version: "1", Lossy: []string{"custom_property"},
				Rule: domain.ForgeBranchRule{
					Name: "org-wide", Targets: []string{"release/**"}, BlockDeletion: ptr(true),
					Unknown: []string{domain.ForgeRuleBypassActors}, Unmodeled: []string{"test:signatures"},
				},
			},
		},
	}
}

const applyRepoID = 7

var applyActor = domain.ForgeApplyActor{ID: "u1", Name: "somebody", AuthMethod: "oidc"}

// applyWorld is Combine's side, in memory.
type applyWorld struct {
	t     *testing.T
	forge ApplyForge
	ref   domain.ForgeRepoRef
	a     *domain.ForgeApplier

	lock sync.Mutex // LockForgeApply

	mu       sync.Mutex
	in       domain.ForgeApplyInputs
	pending  *domain.ForgeApplyPending
	audits   []domain.ForgeApplyAudit
	saveErr  error
	auditErr map[domain.ForgeApplyEvent]error
}

// ForgeApplyInputs implements domain.ForgeApplySource.
func (w *applyWorld) ForgeApplyInputs(context.Context, int64) (*domain.ForgeApplyInputs, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	in := w.in
	return &in, nil
}

// LockForgeApply implements domain.ForgeApplyJournal.
func (w *applyWorld) LockForgeApply(context.Context, int64) (func(), error) {
	w.lock.Lock()
	return w.lock.Unlock, nil
}

// PendingForgeApply implements domain.ForgeApplyJournal.
func (w *applyWorld) PendingForgeApply(context.Context, int64) (*domain.ForgeApplyPending, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending == nil {
		return nil, domain.ErrNotFound
	}
	p := *w.pending
	return &p, nil
}

// SavePendingForgeApply implements domain.ForgeApplyJournal.
func (w *applyWorld) SavePendingForgeApply(ctx context.Context, p domain.ForgeApplyPending) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.saveErr != nil {
		return w.saveErr
	}
	w.pending = &p
	return nil
}

// ClearPendingForgeApply implements domain.ForgeApplyJournal.
func (w *applyWorld) ClearPendingForgeApply(ctx context.Context, _ int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	w.pending = nil
	return nil
}

// AuditForgeApply implements domain.ForgeApplyAuditor.
func (w *applyWorld) AuditForgeApply(ctx context.Context, a domain.ForgeApplyAudit) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := w.auditErr[a.Event]; err != nil {
		return err
	}
	w.audits = append(w.audits, a)
	return nil
}

func (w *applyWorld) lastAudit() domain.ForgeApplyAudit {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.audits) == 0 {
		return domain.ForgeApplyAudit{}
	}
	return w.audits[len(w.audits)-1]
}

func (w *applyWorld) live() domain.ForgeLiveState {
	w.t.Helper()
	live, err := w.forge.ReadForgeLive(w.t.Context(), w.ref)
	if err != nil {
		w.t.Fatal(err)
	}
	return *live
}

func (w *applyWorld) run(mode domain.ForgeApplyMode, token string) (*domain.ForgeApplyResult, error) {
	return w.a.Apply(w.t.Context(), domain.ForgeApplyRequest{
		RepoID: applyRepoID, Mode: mode, ExpectedDesiredRevision: w.in.Revision, PlanToken: token, Actor: applyActor,
	})
}

func (w *applyWorld) preview() *domain.ForgeApplyResult {
	w.t.Helper()
	res, err := w.run(domain.ForgeApplyPreview, "")
	if err != nil {
		w.t.Fatalf("preview: %v", err)
	}
	return res
}

func (w *applyWorld) reconcile(accept string) (*domain.ForgeReconcileResult, error) {
	return w.a.Reconcile(w.t.Context(), domain.ForgeReconcileRequest{RepoID: applyRepoID, Actor: applyActor, AcceptFingerprint: accept})
}

// refused checks a refusal: its reason, its audit entry, and that nothing was written.
func (w *applyWorld) refused(res *domain.ForgeApplyResult, err error, want domain.ForgeApplyRefusal) {
	w.t.Helper()
	w.refusedAfter(0, res, err, want)
}

func (w *applyWorld) refusedAfter(writes int, res *domain.ForgeApplyResult, err error, want domain.ForgeApplyRefusal) {
	w.t.Helper()
	var refusal *domain.ForgeApplyRefusedError
	if !errors.As(err, &refusal) || !errors.Is(err, domain.ErrForgeApplyRefused) || refusal.Reason != want || res != nil {
		w.t.Fatalf("result = %+v, %v; want a refusal: %s", res, err, want)
	}
	if n := w.forge.Writes(w.ref); n != writes {
		w.t.Errorf("%d writes, want %d", n, writes)
	}
	if a := w.lastAudit(); a.Event != domain.ForgeApplyAuditRefused || a.Reason != want || a.RepoID != applyRepoID || a.Actor != applyActor || a.At.IsZero() {
		w.t.Errorf("last audit entry = %+v, want the refusal", a)
	}
}

func (w *applyWorld) outcomes(ops []domain.ForgeApplyOperationResult, want ...domain.ForgeApplyOutcome) {
	w.t.Helper()
	got := make([]domain.ForgeApplyOutcome, len(ops))
	for i, op := range ops {
		got[i] = op.Outcome
	}
	if !slices.Equal(got, want) {
		w.t.Fatalf("outcomes = %v, want %v: %s", got, want, asJSON(w.t, ops))
	}
}

func liveRule(live domain.ForgeLiveState, id string) *domain.ForgeLiveRule {
	for i := range live.Rules {
		if live.Rules[i].ID == id {
			return &live.Rules[i]
		}
	}
	return nil
}

// desiredFixture changes the trunk rule and the description, creates a rule and
// deletes the rule for releases: one operation of each kind.
func desiredFixture() domain.ForgeDesiredSettings {
	return domain.ForgeDesiredSettings{
		Settings: &domain.ForgeRepoSettings{Description: ptr("Changed")},
		BranchRules: []domain.ForgeBranchRule{
			{Name: "protect-trunk", Targets: []string{domain.ForgeTargetDefaultBranch}, RequiredApprovals: ptr(2)},
			{Name: "docs", Targets: []string{"docs/*"}, BlockDeletion: ptr(true)},
		},
	}
}

var allApplied = []domain.ForgeApplyOutcome{domain.ForgeApplyApplied, domain.ForgeApplyApplied, domain.ForgeApplyApplied, domain.ForgeApplyApplied}

// RunApply runs the conformance suite of domain.ForgeSettingsWriter, together with the
// planner and applier of the domain.
func RunApply(t *testing.T, h ApplyHarness) {
	errLost := errors.New("connection lost")
	world := func(t *testing.T, change ...func(*domain.ForgeLiveState)) *applyWorld {
		t.Helper()
		live := FixtureLive(h.Upstream)
		for _, c := range change {
			c(&live)
		}
		w := &applyWorld{t: t, forge: h.New(t, live), ref: h.Upstream.Ref, auditErr: map[domain.ForgeApplyEvent]error{}}
		w.in = domain.ForgeApplyInputs{
			RepoID: applyRepoID, Upstream: h.Upstream.Ref, Revision: 3, Desired: desiredFixture(), WritesEnabled: true,
			Publish: domain.ForgePublishTarget{DefaultBranch: "main"},
		}
		w.a = domain.NewForgeApplier(w.forge, w, w, w)
		return w
	}
	reject := func(err error) error { return errors.Join(domain.ErrForgeWriteRejected, err) }

	t.Run("ReadLive", func(t *testing.T) {
		w := world(t)
		got, want := w.live(), FixtureLive(h.Upstream)
		if got.FetchedAt.IsZero() || got.Upstream != h.Upstream {
			t.Errorf("live state = %s", asJSON(t, got))
		}
		a, err := got.Fingerprint()
		b, werr := want.Fingerprint()
		if err != nil || werr != nil || a != b {
			t.Errorf("live state =\n%s\nwant\n%s", asJSON(t, got), asJSON(t, want))
		}
		if _, err := w.forge.ReadForgeLive(t.Context(), domain.ForgeRepoRef{Host: w.ref.Host, Owner: w.ref.Owner, Name: "missing"}); !errors.Is(err, domain.ErrForgeRepoNotFound) {
			t.Errorf("a missing repository = %v, want ErrForgeRepoNotFound", err)
		}
	})

	t.Run("ModeIsExplicit", func(t *testing.T) {
		for _, mode := range []domain.ForgeApplyMode{"", "UNSPECIFIED", "apply", "DRY_RUN"} {
			w := world(t)
			res, err := w.run(mode, "token")
			w.refused(res, err, domain.ForgeApplyRefusedMode)
		}
	})

	t.Run("RevisionIsExpected", func(t *testing.T) {
		for _, mode := range []domain.ForgeApplyMode{domain.ForgeApplyPreview, domain.ForgeApplyApply} {
			for _, revision := range []int64{0, -1, 2, 4} {
				w := world(t)
				token := w.preview().PlanToken
				res, err := w.a.Apply(t.Context(), domain.ForgeApplyRequest{RepoID: applyRepoID, Mode: mode, ExpectedDesiredRevision: revision, PlanToken: token, Actor: applyActor})
				w.refused(res, err, domain.ForgeApplyRefusedRevision)
			}
		}
	})

	t.Run("PreviewWritesNothing", func(t *testing.T) {
		w := world(t)
		w.in.WritesEnabled = false // a preview needs no switch
		before := w.live()
		res := w.preview()
		w.outcomes(res.Operations, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned)
		if res.After != nil {
			t.Errorf("a preview has a state after it: %s", asJSON(t, res.After))
		}
		if w.forge.Writes(w.ref) != 0 || !reflect.DeepEqual(w.live().Rules, before.Rules) || w.pending != nil {
			t.Error("a preview changed something")
		}
		if a := w.lastAudit(); a.Event != domain.ForgeApplyAuditPreviewed || a.PlanToken != res.PlanToken {
			t.Errorf("audit = %+v", a)
		}
		if again := w.preview(); again.PlanToken != res.PlanToken {
			t.Error("the token of the same plan changed")
		}
	})

	t.Run("AppliesAndKeepsTheRest", func(t *testing.T) {
		w := world(t)
		res, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken)
		if err != nil {
			t.Fatal(err)
		}
		w.outcomes(res.Operations, allApplied...)
		kinds := []domain.ForgeApplyOpKind{}
		for _, op := range res.Operations {
			kinds = append(kinds, op.Operation.Kind)
		}
		if want := []domain.ForgeApplyOpKind{domain.ForgeApplyCreateRule, domain.ForgeApplyUpdateRule, domain.ForgeApplyUpdateSettings, domain.ForgeApplyDeleteRule}; !slices.Equal(kinds, want) {
			t.Errorf("operations = %v, want %v", kinds, want)
		}
		live, want := w.live(), FixtureLive(h.Upstream)
		wantSettings := want.Settings
		wantSettings.Description = ptr("Changed")
		if !reflect.DeepEqual(live.Settings, wantSettings) || !slices.Equal(live.OpaqueSettings, want.OpaqueSettings) {
			t.Errorf("settings = %s", asJSON(t, live))
		}
		trunk, wantTrunk := liveRule(live, LiveTrunkID), liveRule(want, LiveTrunkID)
		wantTrunk.Rule.RequiredApprovals = ptr(2)
		if trunk == nil || !reflect.DeepEqual(trunk.Rule, wantTrunk.Rule) || !slices.Equal(trunk.Opaque, wantTrunk.Opaque) {
			t.Errorf("the updated rule = %s\nwant %s", asJSON(t, trunk), asJSON(t, wantTrunk))
		}
		if liveRule(live, LiveReleasesID) != nil {
			t.Error("the rule that isn't desired is still there")
		}
		if got := liveRule(live, LiveInheritedID); got == nil || !reflect.DeepEqual(*got, *liveRule(want, LiveInheritedID)) {
			t.Errorf("the inherited rule = %s", asJSON(t, got))
		}
		if res.After == nil || !reflect.DeepEqual(res.After.Rules, live.Rules) {
			t.Error("After isn't what the forge says")
		}
		if n := len(w.audits); n != 3 || w.audits[1].Event != domain.ForgeApplyAuditStarted || w.audits[2].Event != domain.ForgeApplyAuditCompleted {
			t.Errorf("audit = %+v", w.audits)
		}
		if w.pending != nil {
			t.Error("confirmed writes are still pending")
		}
		if again := w.preview(); len(again.Operations) != 0 {
			t.Errorf("a second plan = %s", asJSON(t, again.Operations))
		}
	})

	t.Run("NilKeepsAndEmptyClears", func(t *testing.T) {
		w := world(t)
		w.in.Desired = domain.ForgeDesiredSettings{Settings: &domain.ForgeRepoSettings{Homepage: ptr("https://example.com")}}
		if res := w.preview(); len(res.Operations) != 0 {
			t.Errorf("nothing differs, but the plan is %s", asJSON(t, res.Operations))
		}

		w.in.Desired = domain.ForgeDesiredSettings{
			Settings: &domain.ForgeRepoSettings{Topics: ptr([]string(nil))},
			BranchRules: []domain.ForgeBranchRule{
				{Name: "protect-trunk", Targets: []string{domain.ForgeTargetDefaultBranch}, RequiredStatusChecks: ptr([]string{}), BypassActors: ptr([]domain.ForgeBypassActor{})},
				{Name: "releases", Targets: []string{"!release/old", "release/*"}},
			},
		}
		res, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken)
		if err != nil {
			t.Fatal(err)
		}
		w.outcomes(res.Operations, domain.ForgeApplyApplied, domain.ForgeApplyApplied)
		live := w.live()
		trunk := liveRule(live, LiveTrunkID).Rule
		if live.Settings.Topics == nil || len(*live.Settings.Topics) != 0 || len(*trunk.RequiredStatusChecks) != 0 || len(*trunk.BypassActors) != 0 {
			t.Errorf("empty lists didn't clear: %s", asJSON(t, live))
		}
		if *live.Settings.Description != *FixtureSettings().Description || *trunk.RequiredApprovals != 1 {
			t.Errorf("fields that aren't managed changed: %s", asJSON(t, live))
		}

		w.in.Desired = domain.ForgeDesiredSettings{BranchRules: []domain.ForgeBranchRule{}}
		if _, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken); err != nil {
			t.Fatal(err)
		}
		if live := w.live(); len(live.Rules) != 1 || live.Rules[0].ID != LiveInheritedID {
			t.Errorf("an empty list of rules left %s", asJSON(t, live.Rules))
		}
	})

	t.Run("RefusesRulesItCannotWrite", func(t *testing.T) {
		own := func(change func(*domain.ForgeLiveRule)) func(*domain.ForgeLiveState) {
			return func(live *domain.ForgeLiveState) { change(liveRule(*live, LiveReleasesID)) }
		}
		for name, c := range map[string]struct {
			change func(*domain.ForgeLiveState)
			want   domain.ForgeApplyRefusal
		}{
			"unknown owner":  {own(func(r *domain.ForgeLiveRule) { r.Ownership = "" }), domain.ForgeApplyRefusedOwnership},
			"strange owner":  {own(func(r *domain.ForgeLiveRule) { r.Ownership = "enterprise?" }), domain.ForgeApplyRefusedOwnership},
			"lossy":          {own(func(r *domain.ForgeLiveRule) { r.Lossy = []string{"x"} }), domain.ForgeApplyRefusedLossy},
			"unmodeled":      {own(func(r *domain.ForgeLiveRule) { r.Rule.Unmodeled = []string{"test:update"} }), domain.ForgeApplyRefusedLossy},
			"hidden field":   {own(func(r *domain.ForgeLiveRule) { r.Rule.Unknown = []string{domain.ForgeRuleBypassActors} }), domain.ForgeApplyRefusedLossy},
			"missing field":  {own(func(r *domain.ForgeLiveRule) { r.Rule.BypassActors = nil }), domain.ForgeApplyRefusedLossy},
			"same name":      {own(func(r *domain.ForgeLiveRule) { r.Rule.Name = "protect-trunk" }), domain.ForgeApplyRefusedCollision},
			"other case":     {own(func(r *domain.ForgeLiveRule) { r.Rule.Name = "Docs" }), domain.ForgeApplyRefusedCollision},
			"as inherited":   {own(func(r *domain.ForgeLiveRule) { r.Rule.Name = "org-wide" }), domain.ForgeApplyRefusedCollision},
			"inherited name": {func(l *domain.ForgeLiveState) { liveRule(*l, LiveInheritedID).Rule.Name = "docs" }, domain.ForgeApplyRefusedCollision},
			"unknown rules":  {func(l *domain.ForgeLiveState) { l.Unknown = []string{domain.ForgeBranchRulesField} }, domain.ForgeApplyRefusedUnreadable},
			"unknown setting": {func(l *domain.ForgeLiveState) {
				l.Settings.Description, l.Settings.Unknown = nil, []string{domain.ForgeFieldDescription}
			}, domain.ForgeApplyRefusedUnreadable},
		} {
			t.Run(name, func(t *testing.T) {
				w := world(t, c.change)
				res, err := w.run(domain.ForgeApplyPreview, "")
				w.refused(res, err, c.want)

				// The same after a good preview.
				w = world(t)
				token := w.preview().PlanToken
				w.forge.ChangeLive(w.ref, c.change)
				res, err = w.run(domain.ForgeApplyApply, token)
				w.refused(res, err, c.want)
			})
		}
	})

	t.Run("RefusesStalePlans", func(t *testing.T) {
		for name, change := range map[string]func(w *applyWorld){
			"unmanaged setting": func(w *applyWorld) {
				w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) { l.Settings.Homepage = ptr("https://other.example") })
			},
			"opaque setting": func(w *applyWorld) {
				w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) { l.OpaqueSettings[0].Value = "false" })
			},
			"opaque field of a rule": func(w *applyWorld) {
				w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) { liveRule(*l, LiveTrunkID).Opaque[0].Value = "false" })
			},
			"inherited rule": func(w *applyWorld) {
				w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) { liveRule(*l, LiveInheritedID).Rule.Targets = []string{"x"} })
			},
			"replaced rule": func(w *applyWorld) {
				w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) { liveRule(*l, LiveTrunkID).ID = "99" })
			},
			"replaced repository": func(w *applyWorld) { w.forge.SetID(w.ref, "another") },
			"other operations":    func(w *applyWorld) { w.in.Desired.Settings.Description = ptr("Not reviewed") },
		} {
			t.Run(name, func(t *testing.T) {
				w := world(t)
				token := w.preview().PlanToken
				change(w)
				res, err := w.run(domain.ForgeApplyApply, token)
				w.refused(res, err, domain.ForgeApplyRefusedDrift)
			})
		}
		w := world(t)
		token := w.preview().PlanToken
		w.in.Revision++
		res, err := w.run(domain.ForgeApplyApply, token)
		w.refused(res, err, domain.ForgeApplyRefusedDrift)
		res, err = w.run(domain.ForgeApplyApply, "")
		w.refused(res, err, domain.ForgeApplyRefusedRequest)
	})

	t.Run("NeedsTheSwitch", func(t *testing.T) {
		w := world(t)
		token := w.preview().PlanToken
		w.in.WritesEnabled = false
		res, err := w.run(domain.ForgeApplyApply, token)
		w.refused(res, err, domain.ForgeApplyRefusedDisabled)
	})

	t.Run("Lockout", func(t *testing.T) {
		w := world(t)
		w.in.Desired.BranchRules[1].Targets = []string{"feat/**"}
		w.in.Desired.BranchRules[1].RequirePullRequest = ptr(true)
		for name, approval := range map[string]*domain.ForgeLockoutApproval{
			"none":           nil,
			"not allowed":    {RepoID: applyRepoID, Revision: 3, ApprovedBy: "admin"},
			"older revision": {RepoID: applyRepoID, Revision: 2, AllowLockout: true},
			"other repo":     {RepoID: 8, Revision: 3, AllowLockout: true},
		} {
			w.in.LockoutApproval = approval
			res, err := w.run(domain.ForgeApplyPreview, "")
			if !errors.Is(err, domain.ErrForgeLockout) {
				t.Errorf("%s: %v, want ErrForgeLockout", name, err)
			}
			w.refused(res, err, domain.ForgeApplyRefusedLockout)
		}

		w.in.LockoutApproval = &domain.ForgeLockoutApproval{RepoID: applyRepoID, Revision: 3, AllowLockout: true, ApprovedBy: "admin"}
		res := w.preview()
		if res.Plan.LockoutOverride == "" || w.lastAudit().LockoutOverride == "" {
			t.Error("the plan or its audit entry doesn't show the lockout")
		}
		w.in.LockoutApproval = nil
		refused, err := w.run(domain.ForgeApplyApply, res.PlanToken)
		w.refused(refused, err, domain.ForgeApplyRefusedLockout)
		w.in.LockoutApproval = &domain.ForgeLockoutApproval{RepoID: applyRepoID, Revision: 3, AllowLockout: true, ApprovedBy: "admin"}
		if _, err := w.run(domain.ForgeApplyApply, res.PlanToken); err != nil {
			t.Error(err)
		}
	})

	t.Run("LockoutSinceThePreview", func(t *testing.T) {
		w := world(t)
		token := w.preview().PlanToken
		w.in.Publish.AllowTrunkPush = true // the trunk rule doesn't let Combine through
		res, err := w.run(domain.ForgeApplyApply, token)
		w.refused(res, err, domain.ForgeApplyRefusedLockout)
	})

	t.Run("RejectedWrite", func(t *testing.T) {
		w := world(t)
		w.forge.FailWrite(w.ref, 1, false, reject(errors.New("invalid")))
		res, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken)
		if !errors.Is(err, domain.ErrForgeApplyIncomplete) {
			t.Fatalf("error = %v, want ErrForgeApplyIncomplete", err)
		}
		w.outcomes(res.Operations, domain.ForgeApplyApplied, domain.ForgeApplyFailed, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned)
		if n := w.forge.Writes(w.ref); n != 2 {
			t.Errorf("%d writes, want none after the failed one", n)
		}
		if w.lastAudit().Event != domain.ForgeApplyAuditIncomplete || w.pending != nil || res.After == nil {
			t.Errorf("audit = %+v, pending = %+v", w.lastAudit(), w.pending)
		}
		// Nothing is ambiguous, so the rest can be planned and applied.
		res, err = w.run(domain.ForgeApplyApply, w.preview().PlanToken)
		if err != nil {
			t.Fatal(err)
		}
		w.outcomes(res.Operations, allApplied[:3]...)
	})

	t.Run("AmbiguousWrite", func(t *testing.T) {
		for name, applied := range map[string]bool{"made": true, "not made": false} {
			for n, kind := range []domain.ForgeApplyOpKind{domain.ForgeApplyCreateRule, domain.ForgeApplyUpdateRule, domain.ForgeApplyUpdateSettings, domain.ForgeApplyDeleteRule} {
				t.Run(string(kind)+" "+name, func(t *testing.T) {
					w := world(t)
					w.forge.FailWrite(w.ref, n, applied, errLost)
					res, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken)
					if !errors.Is(err, domain.ErrForgeApplyIncomplete) {
						t.Fatalf("error = %v, want ErrForgeApplyIncomplete", err)
					}
					if op := res.Operations[n]; op.Operation.Kind != kind || op.Outcome != domain.ForgeApplyUnknown {
						t.Fatalf("operation = %+v, want an unknown %s", op, kind)
					}
					refused, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken)
					w.refusedAfter(n+1, refused, err, domain.ForgeApplyRefusedUnreconciled)

					got, err := w.reconcile("")
					if err != nil || !got.Resolved {
						t.Fatalf("reconcile = %+v, %v", got, err)
					}
					want := domain.ForgeApplyFailed
					if applied {
						want = domain.ForgeApplyApplied
					}
					if got.Operations[n].Outcome != want || w.lastAudit().Event != domain.ForgeApplyAuditReconciled {
						t.Errorf("reconciled = %+v, want %s", got.Operations[n], want)
					}
					if w.forge.Writes(w.ref) != n+1 {
						t.Error("reconciling wrote to the forge")
					}
					if _, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken); err != nil {
						t.Errorf("apply after reconciling: %v", err)
					}
				})
			}
		}
	})

	t.Run("AmbiguousWriteThatStaysUnclear", func(t *testing.T) {
		w := world(t)
		w.forge.FailWrite(w.ref, 1, true, errLost)
		if _, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken); !errors.Is(err, domain.ErrForgeApplyIncomplete) {
			t.Fatal(err)
		}
		w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) { liveRule(*l, LiveTrunkID).Rule.RequiredApprovals = ptr(5) })
		got, err := w.reconcile("")
		if err != nil || got.Resolved || w.pending == nil {
			t.Fatalf("reconcile = %+v, %v; want it unresolved", got, err)
		}
		if _, err := w.reconcile("another"); !errors.Is(err, domain.ErrForgeApplyRefused) || w.lastAudit().Reason != domain.ForgeApplyRefusedDrift {
			t.Errorf("accepting another state = %v, want a refusal", err)
		}
		got, err = w.reconcile(got.LiveFingerprint)
		if err != nil || !got.Resolved || w.pending != nil || got.Operations[1].Outcome != domain.ForgeApplyUnknown {
			t.Fatalf("reconcile = %+v, %v; want it accepted, with the write still unknown", got, err)
		}
	})

	t.Run("FailedReadback", func(t *testing.T) {
		w := world(t)
		token := w.preview().PlanToken
		w.forge.FailRead(w.ref, 1, errLost)
		res, err := w.run(domain.ForgeApplyApply, token)
		if !errors.Is(err, domain.ErrForgeApplyIncomplete) {
			t.Fatalf("error = %v, want ErrForgeApplyIncomplete", err)
		}
		w.outcomes(res.Operations, domain.ForgeApplyUnknown, domain.ForgeApplyUnknown, domain.ForgeApplyUnknown, domain.ForgeApplyUnknown)
		if res.After != nil {
			t.Errorf("a state was made up: %s", asJSON(t, res.After))
		}
		w.forge.FailRead(w.ref, 0, errLost)
		if _, err := w.reconcile(""); !errors.Is(err, domain.ErrForgeApplyRefused) || w.pending == nil {
			t.Errorf("reconciling without reading = %v, want a refusal", err)
		}
		got, err := w.reconcile("")
		if err != nil {
			t.Fatal(err)
		}
		w.outcomes(got.Operations, allApplied...)
	})

	t.Run("AcceptedButNotAsAsked", func(t *testing.T) {
		w := world(t)
		w.forge.FailWrite(w.ref, 1, false, nil) // says yes and does nothing
		res, err := w.run(domain.ForgeApplyApply, w.preview().PlanToken)
		if !errors.Is(err, domain.ErrForgeApplyIncomplete) || w.pending == nil {
			t.Fatalf("error = %v, pending = %+v", err, w.pending)
		}
		w.outcomes(res.Operations, domain.ForgeApplyApplied, domain.ForgeApplyUnknown, domain.ForgeApplyApplied, domain.ForgeApplyApplied)

		w = world(t)
		w.a = domain.NewForgeApplier(afterWrite{w.forge, func() {
			w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) { l.OpaqueSettings, liveRule(*l, LiveTrunkID).Opaque = nil, nil })
		}}, w, w, w)
		w.in.Desired.BranchRules = w.in.Desired.BranchRules[:1]
		w.in.Desired.BranchRules = append(w.in.Desired.BranchRules, domain.ForgeBranchRule{Name: "releases", Targets: []string{"!release/old", "release/*"}})
		w.in.Desired.Settings = nil
		res, err = w.run(domain.ForgeApplyApply, w.preview().PlanToken)
		if !errors.Is(err, domain.ErrForgeApplyIncomplete) {
			t.Fatalf("a write that lost opaque fields = %v, want ErrForgeApplyIncomplete", err)
		}
		w.outcomes(res.Operations, domain.ForgeApplyUnknown)
	})

	t.Run("UnreadableForge", func(t *testing.T) {
		w := world(t)
		w.forge.FailRead(w.ref, 0, errLost)
		res, err := w.run(domain.ForgeApplyPreview, "")
		if !errors.Is(err, errLost) {
			t.Errorf("error = %v, want its cause", err)
		}
		w.refused(res, err, domain.ForgeApplyRefusedUnreadable)
	})

	t.Run("RecordsBeforeWriting", func(t *testing.T) {
		w := world(t)
		token := w.preview().PlanToken
		w.saveErr = errLost
		res, err := w.run(domain.ForgeApplyApply, token)
		w.refused(res, err, domain.ForgeApplyRefusedUnavailable)
		w.saveErr, w.auditErr[domain.ForgeApplyAuditStarted] = nil, errLost
		res, err = w.run(domain.ForgeApplyApply, token)
		w.refused(res, err, domain.ForgeApplyRefusedUnavailable)

		// Without the last entry, the writes need reconciling, which makes one.
		w.auditErr = map[domain.ForgeApplyEvent]error{domain.ForgeApplyAuditCompleted: errLost}
		if res, err = w.run(domain.ForgeApplyApply, token); !errors.Is(err, errLost) || res == nil || w.pending == nil {
			t.Fatalf("result = %+v, %v; want the error of the audit trail", res, err)
		}
		if got, err := w.reconcile(""); err != nil || !got.Resolved {
			t.Errorf("reconcile = %+v, %v", got, err)
		}
	})

	t.Run("CallerIsGone", func(t *testing.T) {
		w := world(t)
		token := w.preview().PlanToken
		ctx, cancel := context.WithCancel(t.Context())
		// The caller leaves during the last check before the first write.
		w.a = domain.NewForgeApplier(w.forge, w, cancelOnSave{w, cancel}, w)
		res, err := w.a.Apply(ctx, domain.ForgeApplyRequest{RepoID: applyRepoID, Mode: domain.ForgeApplyApply, ExpectedDesiredRevision: 3, PlanToken: token, Actor: applyActor})
		if !errors.Is(err, domain.ErrForgeApplyIncomplete) {
			t.Fatal(err)
		}
		w.outcomes(res.Operations, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned)
		if w.forge.Writes(w.ref) != 0 || w.pending != nil || w.lastAudit().Event != domain.ForgeApplyAuditIncomplete {
			t.Errorf("pending = %+v, audit = %+v", w.pending, w.lastAudit())
		}

		// The caller leaves after the first write, which is still read back and recorded.
		w = world(t)
		token = w.preview().PlanToken
		ctx, cancel = context.WithCancel(t.Context())
		w.a = domain.NewForgeApplier(afterWrite{w.forge, cancel}, w, w, w)
		res, err = w.a.Apply(ctx, domain.ForgeApplyRequest{RepoID: applyRepoID, Mode: domain.ForgeApplyApply, ExpectedDesiredRevision: 3, PlanToken: token, Actor: applyActor})
		if !errors.Is(err, domain.ErrForgeApplyIncomplete) || errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		w.outcomes(res.Operations, domain.ForgeApplyApplied, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned, domain.ForgeApplyPlanned)
		if res.After == nil || w.pending != nil || w.lastAudit().Event != domain.ForgeApplyAuditIncomplete {
			t.Errorf("pending = %+v, audit = %+v", w.pending, w.lastAudit())
		}
	})

	t.Run("OneAtATime", func(t *testing.T) {
		w := world(t)
		token := w.preview().PlanToken
		const n = 8
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() { _, errs[i] = w.run(domain.ForgeApplyApply, token) })
		}
		wg.Wait()
		applied := 0
		for _, err := range errs {
			var refusal *domain.ForgeApplyRefusedError
			switch {
			case err == nil:
				applied++
			case !errors.As(err, &refusal) || refusal.Reason != domain.ForgeApplyRefusedDrift:
				t.Errorf("error = %v, want a refusal of the stale plan", err)
			}
		}
		if writes := w.forge.Writes(w.ref); applied != 1 || writes != 4 {
			t.Errorf("%d of %d applied with %d writes, want 1 with 4", applied, n, writes)
		}
	})

	t.Run("WriterChecksWhatItReplaces", func(t *testing.T) {
		w := world(t)
		plan := w.preview().Plan
		other := h.Upstream
		other.RepoID = "another"
		if err := w.forge.WriteForgeOperation(t.Context(), other, plan.Operations[0]); !errors.Is(err, domain.ErrForgeWriteRejected) {
			t.Errorf("a write to another repository = %v, want ErrForgeWriteRejected", err)
		}
		w.forge.ChangeLive(w.ref, func(l *domain.ForgeLiveState) {
			l.Settings.Homepage = ptr("https://other.example")
			liveRule(*l, LiveTrunkID).Version = "5"
			liveRule(*l, LiveReleasesID).Ownership = domain.ForgeRuleInherited
			l.Rules = append(l.Rules, domain.ForgeLiveRule{ID: "12", Ownership: domain.ForgeRuleRepoOwned, Rule: domain.ForgeBranchRule{Name: "docs", Targets: []string{"x"}}})
		})
		before := w.live()
		for _, op := range plan.Operations {
			if err := w.forge.WriteForgeOperation(t.Context(), h.Upstream, op); !errors.Is(err, domain.ErrForgeWriteRejected) {
				t.Errorf("%s on something that changed = %v, want ErrForgeWriteRejected", op.Kind, err)
			}
		}
		if after := w.live(); !reflect.DeepEqual(after.Rules, before.Rules) || !reflect.DeepEqual(after.Settings, before.Settings) {
			t.Error("a rejected write changed something")
		}
	})
}

// afterWrite does something after each write.
type afterWrite struct {
	ApplyForge
	then func()
}

// WriteForgeOperation implements domain.ForgeSettingsWriter.
func (a afterWrite) WriteForgeOperation(ctx context.Context, repo domain.ForgeUpstreamIdentity, op domain.ForgeApplyOperation) error {
	defer a.then()
	return a.ApplyForge.WriteForgeOperation(ctx, repo, op)
}

// cancelOnSave cancels the caller's context when the writes are recorded.
type cancelOnSave struct {
	*applyWorld
	cancel func()
}

// SavePendingForgeApply implements domain.ForgeApplyJournal.
func (c cancelOnSave) SavePendingForgeApply(ctx context.Context, p domain.ForgeApplyPending) error {
	defer c.cancel()
	return c.applyWorld.SavePendingForgeApply(ctx, p)
}
