package domain_test

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

type ownership = domain.CIOwnership

func TestNewCIOwnership(t *testing.T) {
	for remote, want := range map[bool]domain.CIOwner{false: domain.CIOwnerLocal, true: domain.CIOwnerExternal} {
		o := domain.NewCIOwnership(remote)
		if o != (ownership{HasExternalRemote: remote, Owner: want, OwnerEpoch: 1}) || o.Validate() != nil {
			t.Errorf("remote %v: %+v", remote, o)
		}
	}
}

func TestCIOwnershipValidate(t *testing.T) {
	for _, o := range []ownership{
		{},
		{HasExternalRemote: true, Owner: "other", OwnerEpoch: 1},
		{HasExternalRemote: true, Owner: domain.CIOwnerLocal},
		{Owner: domain.CIOwnerExternal, OwnerEpoch: 1},
		{Owner: domain.CIOwnerToLocal, OwnerEpoch: 1},
		{Owner: domain.CIOwnerToExternal, OwnerEpoch: 1},
	} {
		if err := o.Validate(); !errors.Is(err, domain.ErrCIOwnershipInvalid) {
			t.Errorf("%+v: %v", o, err)
		}
		if _, err := o.BeginLocal(); !errors.Is(err, domain.ErrCIOwnershipInvalid) {
			t.Errorf("%+v changed: %v", o, err)
		}
	}
}

// Every change is tried from every owner, with all conditions met.
func TestCIOwnershipTransitions(t *testing.T) {
	changes := map[string]struct {
		from, to domain.CIOwner
		do       func(ownership) (ownership, error)
	}{
		"begin local": {domain.CIOwnerExternal, domain.CIOwnerToLocal, ownership.BeginLocal},
		"complete local": {domain.CIOwnerToLocal, domain.CIOwnerLocal, func(o ownership) (ownership, error) {
			return o.CompleteLocal(domain.CIRemoteDisabled, true)
		}},
		"cancel local":   {domain.CIOwnerToLocal, domain.CIOwnerExternal, ownership.CancelLocal},
		"begin external": {domain.CIOwnerLocal, domain.CIOwnerToExternal, ownership.BeginExternal},
		"complete external": {domain.CIOwnerToExternal, domain.CIOwnerExternal, func(o ownership) (ownership, error) {
			return o.CompleteExternal(domain.CIRemoteEnabled, true)
		}},
	}
	for name, c := range changes {
		for _, owner := range []domain.CIOwner{domain.CIOwnerExternal, domain.CIOwnerToLocal, domain.CIOwnerLocal, domain.CIOwnerToExternal} {
			before := ownership{HasExternalRemote: true, Owner: owner, OwnerEpoch: 7}
			got, err := c.do(before)
			if owner == c.from {
				if want := (ownership{HasExternalRemote: true, Owner: c.to, OwnerEpoch: 8}); err != nil || got != want {
					t.Errorf("%s from %s: %+v, %v", name, owner, got, err)
				}
			} else if !errors.Is(err, domain.ErrCITransition) || got != before {
				t.Errorf("%s from %s: %+v, %v", name, owner, got, err)
			}
		}
		// A repository that was never connected has nowhere to move to.
		local := domain.NewCIOwnership(false)
		if got, err := c.do(local); !errors.Is(err, domain.ErrCITransition) || got != local {
			t.Errorf("%s without a remote: %+v, %v", name, got, err)
		}
		last := ownership{HasExternalRemote: true, Owner: c.from, OwnerEpoch: math.MaxUint64}
		if got, err := c.do(last); !errors.Is(err, domain.ErrCIOwnershipInvalid) || got != last {
			t.Errorf("%s after the last epoch: %+v, %v", name, got, err)
		}
	}
}

func TestCIOwnershipConditions(t *testing.T) {
	toLocal := ownership{HasExternalRemote: true, Owner: domain.CIOwnerToLocal, OwnerEpoch: 2}
	toExternal := ownership{HasExternalRemote: true, Owner: domain.CIOwnerToExternal, OwnerEpoch: 4}
	for _, remote := range []domain.CIRemoteState{domain.CIRemoteUnknown, domain.CIRemoteEnabled, domain.CIRemoteDisabled} {
		for _, ended := range []bool{false, true} {
			got, err := toLocal.CompleteLocal(remote, ended)
			if ok := remote == domain.CIRemoteDisabled && ended; ok != (err == nil) || !ok && (got != toLocal || !errors.Is(err, domain.ErrCINotVerified)) {
				t.Errorf("to local, remote %q, ended %v: %+v, %v", remote, ended, got, err)
			}
			got, err = toExternal.CompleteExternal(remote, ended)
			if ok := remote == domain.CIRemoteEnabled && ended; ok != (err == nil) || !ok && (got != toExternal || !errors.Is(err, domain.ErrCINotVerified)) {
				t.Errorf("to external, remote %q, ended %v: %+v, %v", remote, ended, got, err)
			}
		}
	}
}

var (
	shaA = strings.Repeat("a", 40)
	shaB = strings.Repeat("b", 40)
	tick = time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)

	pushKey     = domain.CILogicalEventKey{RepoID: 1, Kind: domain.WorkflowEventPush, Ref: "refs/heads/main", SHA: shaA}
	tagKey      = domain.CILogicalEventKey{RepoID: 1, Kind: domain.WorkflowEventTag, Ref: "refs/tags/v1", SHA: shaA}
	prKey       = domain.CILogicalEventKey{RepoID: 1, Kind: domain.WorkflowEventPullRequest, Ref: "refs/heads/main", SHA: shaA, PullRequest: 5, Activity: "opened"}
	manualKey   = domain.CILogicalEventKey{RepoID: 1, Kind: domain.WorkflowEventManual, Ref: "refs/heads/main", SHA: shaA, DispatchID: "d1"}
	scheduleKey = domain.CILogicalEventKey{RepoID: 1, Kind: domain.WorkflowEventSchedule, Ref: "refs/heads/main", SHA: shaA, Schedule: "0 1 * * *", ScheduledAt: tick}
)

func eventID(t *testing.T, k domain.CILogicalEventKey) string {
	t.Helper()
	id, err := k.LogicalEventID()
	if err != nil || id == "" {
		t.Fatalf("%+v: %q, %v", k, id, err)
	}
	return id
}

func with(k domain.CILogicalEventKey, change func(*domain.CILogicalEventKey)) domain.CILogicalEventKey {
	change(&k)
	return k
}

func TestLogicalEventIDIsStable(t *testing.T) {
	// Stored IDs must survive a new version of the code.
	const want = "cie_f93ef936c211f82692ead9c0ca7af4174e3827bd84bef5e1ec1043540b2c7d72"
	if got := eventID(t, pushKey); got != want {
		t.Errorf("the ID of a push changed: %s", got)
	}

	// The same push from the API, and from the sync after a move to another owner.
	for _, k := range []domain.CILogicalEventKey{pushKey, tagKey, prKey, manualKey, scheduleKey} {
		first := domain.CIEventDelivery{Event: k, Source: domain.CIEventSourceWebhook, OwnerEpoch: 1}
		again := domain.CIEventDelivery{Event: k, Source: domain.CIEventSourceSync, OwnerEpoch: 3}
		if eventID(t, first.Event) != eventID(t, again.Event) {
			t.Errorf("%s: another ID when it arrives again", k.Kind)
		}
	}
	// Neither may get into the key later.
	key := reflect.TypeFor[domain.CILogicalEventKey]()
	for _, name := range []string{"OwnerEpoch", "Source", "AttemptID", "AttemptEpoch"} {
		if _, ok := key.FieldByName(name); ok {
			t.Errorf("the key of an event has %s", name)
		}
	}
}

func TestLogicalEventIDSame(t *testing.T) {
	type key = domain.CILogicalEventKey
	for name, pair := range map[string][2]key{
		"case of the commit":        {pushKey, with(pushKey, func(k *key) { k.SHA = strings.ToUpper(k.SHA) })},
		"fields of other kinds":     {pushKey, with(pushKey, func(k *key) { k.DispatchID, k.Activity, k.ScheduledAt = "x", "y", tick })},
		"synchronize":               {prKey, with(prKey, func(k *key) { k.Activity = "synchronize" })},
		"unknown activity":          {prKey, with(prKey, func(k *key) { k.Activity = "" })},
		"manual, the ref moved":     {manualKey, with(manualKey, func(k *key) { k.SHA = shaB })},
		"schedule, the ref moved":   {scheduleKey, with(scheduleKey, func(k *key) { k.SHA = "" })},
		"schedule, time zone":       {scheduleKey, with(scheduleKey, func(k *key) { k.ScheduledAt = tick.In(time.FixedZone("x", 3600)) })},
		"schedule, seconds":         {scheduleKey, with(scheduleKey, func(k *key) { k.ScheduledAt = tick.Add(20 * time.Second) })},
		"schedule, spaces in cron ": {scheduleKey, with(scheduleKey, func(k *key) { k.Schedule = " 0  1 * * * " })},
	} {
		if eventID(t, pair[0]) != eventID(t, pair[1]) {
			t.Errorf("%s: different IDs", name)
		}
	}
}

func TestLogicalEventIDDistinct(t *testing.T) {
	type key = domain.CILogicalEventKey
	seen := map[string]string{}
	for name, k := range map[string]key{
		"push":                      pushKey,
		"push, other repository":    with(pushKey, func(k *key) { k.RepoID = 2 }),
		"push, other branch":        with(pushKey, func(k *key) { k.Ref = "refs/heads/next" }),
		"push, other commit":        with(pushKey, func(k *key) { k.SHA = shaB }),
		"tag":                       tagKey,
		"pull request":              prKey,
		"pull request, other":       with(prKey, func(k *key) { k.PullRequest = 6 }),
		"pull request, new head":    with(prKey, func(k *key) { k.SHA = shaB }),
		"pull request, reopened":    with(prKey, func(k *key) { k.Activity = "reopened" }),
		"pull request, other base":  with(prKey, func(k *key) { k.Ref = "refs/heads/next" }),
		"manual":                    manualKey,
		"manual, other request":     with(manualKey, func(k *key) { k.DispatchID = "d2" }),
		"manual, tag":               with(manualKey, func(k *key) { k.Ref = "refs/tags/main" }),
		"schedule":                  scheduleKey,
		"schedule, next tick":       with(scheduleKey, func(k *key) { k.ScheduledAt = tick.Add(24 * time.Hour) }),
		"schedule, other cron line": with(scheduleKey, func(k *key) { k.Schedule = "0 1 * * 3" }),
	} {
		id := eventID(t, k)
		if other, ok := seen[id]; ok {
			t.Errorf("%q and %q have the same ID", name, other)
		}
		seen[id] = name
	}
}

func TestLogicalEventIDInvalid(t *testing.T) {
	type key = domain.CILogicalEventKey
	for name, k := range map[string]key{
		"empty":                {},
		"no repository":        with(pushKey, func(k *key) { k.RepoID = 0 }),
		"short ref":            with(pushKey, func(k *key) { k.Ref = "main" }),
		"empty branch":         with(pushKey, func(k *key) { k.Ref = "refs/heads/" }),
		"push of a tag":        with(pushKey, func(k *key) { k.Ref = "refs/tags/v1" }),
		"tag of a branch":      with(tagKey, func(k *key) { k.Ref = "refs/heads/v1" }),
		"short commit":         with(pushKey, func(k *key) { k.SHA = "aaaaaaa" }),
		"no commit":            with(prKey, func(k *key) { k.SHA = "" }),
		"no pull request":      with(prKey, func(k *key) { k.PullRequest = 0 }),
		"no dispatch ID":       with(manualKey, func(k *key) { k.DispatchID = "" }),
		"no cron":              with(scheduleKey, func(k *key) { k.Schedule = " " }),
		"no time":              with(scheduleKey, func(k *key) { k.ScheduledAt = time.Time{} }),
		"call":                 with(pushKey, func(k *key) { k.Kind = domain.WorkflowEventCall }),
		"event of other forge": with(pushKey, func(k *key) { k.Kind = domain.WorkflowEventOther }),
	} {
		if id, err := k.LogicalEventID(); id != "" || !errors.Is(err, domain.ErrCIEventInvalid) {
			t.Errorf("%s: %q, %v", name, id, err)
		}
	}
}

func TestEvaluateWriteFence(t *testing.T) {
	local := ownership{HasExternalRemote: true, Owner: domain.CIOwnerLocal, OwnerEpoch: 3}
	owner := func(o domain.CIOwner) ownership {
		return ownership{HasExternalRemote: true, Owner: o, OwnerEpoch: 3}
	}
	attempt := domain.CIAttempt{AttemptID: "a2", LogicalEventID: "e", AttemptEpoch: 3, WriteCapable: true}
	at := func(epoch uint64) domain.CIAttempt { a := attempt; a.AttemptEpoch = epoch; return a }
	prior := func(id string, write, uncertain bool) domain.CIAttempt {
		return domain.CIAttempt{AttemptID: id, LogicalEventID: "e", AttemptEpoch: 1, WriteCapable: write, UncertainExternalPublication: uncertain}
	}
	own := attempt
	own.UncertainExternalPublication = true
	refused := func(r domain.CIFenceReason) domain.CIFenceDecision { return domain.CIFenceDecision{Reason: r} }
	reconcile := func(id string) domain.CIFenceDecision {
		return domain.CIFenceDecision{Reason: domain.CIFenceUncertainPublication, ReconcileAttemptID: id}
	}
	allowed := domain.CIFenceDecision{Allowed: true}
	for name, tc := range map[string]struct {
		current ownership
		attempt domain.CIAttempt
		prior   []domain.CIAttempt
		want    domain.CIFenceDecision
	}{
		"current":                 {local, attempt, nil, allowed},
		"never connected":         {domain.NewCIOwnership(false), at(1), nil, allowed},
		"older epoch":             {local, at(1), nil, refused(domain.CIFenceStaleEpoch)},
		"newer epoch":             {local, at(4), nil, refused(domain.CIFenceStaleEpoch)},
		"forge owns":              {owner(domain.CIOwnerExternal), attempt, nil, refused(domain.CIFenceNotOwner)},
		"moving to local":         {owner(domain.CIOwnerToLocal), attempt, nil, refused(domain.CIFenceNotOwner)},
		"moving to the forge":     {owner(domain.CIOwnerToExternal), attempt, nil, refused(domain.CIFenceNotOwner)},
		"zero values":             {ownership{}, domain.CIAttempt{}, nil, refused(domain.CIFenceInvalid)},
		"no attempt ID":           {local, domain.CIAttempt{LogicalEventID: "e", AttemptEpoch: 3}, nil, refused(domain.CIFenceInvalid)},
		"no event ID":             {local, domain.CIAttempt{AttemptID: "a", AttemptEpoch: 3}, nil, refused(domain.CIFenceInvalid)},
		"prior is certain":        {local, attempt, []domain.CIAttempt{prior("a1", true, false)}, allowed},
		"prior is uncertain":      {local, attempt, []domain.CIAttempt{prior("a0", true, false), prior("a1", true, true)}, reconcile("a1")},
		"prior couldn't write":    {local, attempt, []domain.CIAttempt{prior("a1", false, true)}, allowed},
		"own write is uncertain":  {local, own, nil, reconcile("a2")},
		"stale before uncertain":  {local, at(1), []domain.CIAttempt{prior("a1", true, true)}, refused(domain.CIFenceStaleEpoch)},
		"uncertain in old epochs": {local, attempt, []domain.CIAttempt{prior("a1", true, true), prior("a0", true, true)}, reconcile("a1")},
	} {
		if got := domain.EvaluateWriteFence(tc.current, tc.attempt, tc.prior); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
}

// An attempt from before a move there and back must not write, although local owns again.
func TestWriteFenceAfterRoundTrip(t *testing.T) {
	o := ownership{HasExternalRemote: true, Owner: domain.CIOwnerLocal, OwnerEpoch: 3}
	attempt := domain.CIAttempt{AttemptID: "a", LogicalEventID: "e", AttemptEpoch: o.OwnerEpoch}
	for _, change := range []func(ownership) (ownership, error){
		ownership.BeginExternal,
		func(o ownership) (ownership, error) { return o.CompleteExternal(domain.CIRemoteEnabled, true) },
		ownership.BeginLocal,
		func(o ownership) (ownership, error) { return o.CompleteLocal(domain.CIRemoteDisabled, true) },
	} {
		var err error
		if o, err = change(o); err != nil {
			t.Fatal(err)
		}
		if d := domain.EvaluateWriteFence(o, attempt, nil); d.Allowed {
			t.Errorf("allowed in %+v", o)
		}
	}
	if o.Owner != domain.CIOwnerLocal || o.OwnerEpoch != 7 {
		t.Errorf("%+v", o)
	}
}

func TestEvaluateRequiredChecks(t *testing.T) {
	type result = domain.CICheckResult
	passed := func(name string) result { return result{Name: name, Conclusion: domain.CICheckPassed} }
	type testCase struct {
		required []string
		results  []result
		blocking []result
	}
	cases := map[string]testCase{
		"none required":      {nil, []result{{Name: "a", Conclusion: domain.CICheckFailed}}, nil},
		"all passed":         {[]string{"a", "b"}, []result{passed("b"), passed("a")}, nil},
		"others don't count": {[]string{"a"}, []result{passed("a"), {Name: "b", Conclusion: domain.CICheckFailed}}, nil},
		"no results":         {[]string{"a", "b", "a"}, nil, []result{{Name: "a", Conclusion: domain.CICheckMissing}, {Name: "b", Conclusion: domain.CICheckMissing}}},
		"another case":       {[]string{"a"}, []result{passed("A")}, []result{{Name: "a", Conclusion: domain.CICheckMissing}}},
		"skip reason wins": {
			[]string{"a"},
			[]result{{Name: "a", Conclusion: domain.CICheckPassed, SkipReason: "[skip ci]"}},
			[]result{{Name: "a", Conclusion: domain.CICheckSkipped, SkipReason: "[skip ci]"}},
		},
		"no conclusion":      {[]string{"a"}, []result{{Name: "a"}}, []result{{Name: "a", Conclusion: domain.CICheckUnresolved}}},
		"unknown conclusion": {[]string{"a"}, []result{{Name: "a", Conclusion: "success"}}, []result{{Name: "a", Conclusion: domain.CICheckUnresolved}}},
		"one of two results": {[]string{"a"}, []result{{Name: "a", Conclusion: domain.CICheckFailed}, passed("a")}, []result{{Name: "a", Conclusion: domain.CICheckFailed}}},
	}
	for _, c := range []domain.CICheckConclusion{
		domain.CICheckFailed, domain.CICheckPending, domain.CICheckSkipped,
		domain.CICheckUnsupported, domain.CICheckUnresolved, domain.CICheckMissing,
	} {
		bad := result{Name: "b", Conclusion: c}
		cases[string(c)] = testCase{[]string{"a", "b"}, []result{passed("a"), bad}, []result{bad}}
	}
	for name, tc := range cases {
		got := domain.EvaluateRequiredChecks(tc.required, tc.results)
		if got.Passed != (len(tc.blocking) == 0) || !reflect.DeepEqual(got.Blocking, tc.blocking) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
