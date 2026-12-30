package storageusage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"
)

const unavailable = commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_STORAGE_UNAVAILABLE

type fakeAppState struct {
	usage AppStateUsage
	err   error
	calls int
}

func (f *fakeAppState) AppStateUsage(context.Context) (*AppStateUsage, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	u := f.usage
	return &u, nil
}

// newAppStateEnv is newEnv with app state. ann has a file of 10 in both of her apps
// and 5 more in one, bob has 10 in one app, and 4 are pending.
func newAppStateEnv(t *testing.T) (*env, *fakeAppState) {
	e := newEnv(t, true)
	state := &fakeAppState{usage: AppStateUsage{
		Users: map[string]UserAppState{
			"ann": {Apps: map[App]int64{{"p", "app_1"}: 15, {"p", "app_3"}: 10}, Size: 15},
			"bob": {Apps: map[App]int64{{"p", "app_4"}: 10}, Size: 10},
		},
		Pending: proto.Int64(4),
	}}
	e.svc.SetAppState(state)
	return e, state
}

func person(user string, v Viewer) Viewer {
	v.ID, v.AppStateUser = "oidc:"+user, user
	return v
}

// buckets returns the kinds and IDs of all buckets.
func buckets(u *commonv1.StorageUsage) string {
	var out []string
	for _, b := range u.GetBuckets() {
		out = append(out, b.GetKind()+":"+b.GetId())
	}
	return strings.Join(out, " ")
}

func TestOwnAppState(t *testing.T) {
	e, _ := newAppStateEnv(t)
	for name, c := range map[string]struct {
		v       Viewer
		buckets string
		visible int64
	}{
		"ann":            {person("ann", viewer(false, "a")), "repository:1 app_state:p/app_1 app_state:p/app_3", 111 + 15},
		"bob":            {person("bob", viewer(false)), "app_state:p/app_4", 10},
		"nobody's":       {person("cat", viewer(false, "a")), "repository:1", 111},
		"not a person":   {viewer(false, "a", "app_1"), "repository:1 bundle:p/app_1", 111 + 67},
		"admin":          {person("bob", viewer(true)), "app_state:p/app_4", 10},
		"admin, no app":  {person("cat", viewer(true)), "", 0},
		"service, admin": {viewer(true), "", 0},
	} {
		u := e.report(c.v, nil)
		if got := buckets(u); got != c.buckets || u.VisibleLiveBytes == nil || u.GetVisibleLiveBytes() != c.visible || u.GetIncomplete() {
			t.Errorf("%s: %v, want %s with %d", name, u, c.buckets, c.visible)
		}
		want := &commonv1.StorageTotals{
			LiveBytes: proto.Int64(711 + 72 + 25), EstimatedReclaimableBytes: proto.Int64(7), PendingGcBytes: proto.Int64(3 + 4),
		}
		if !c.v.ServiceAdmin {
			want = nil
		}
		if !proto.Equal(u.GetFortTotals(), want) {
			t.Errorf("%s: totals = %v, want %v", name, u.GetFortTotals(), want)
		}
		for _, b := range u.GetBuckets() {
			if b.GetKind() == KindAppState && (b.EstimatedReclaimableBytes != nil || "p/"+b.GetName() != b.GetId()) {
				t.Errorf("%s: bucket = %v", name, b)
			}
		}
	}
}

func TestAppStatePagesAndKinds(t *testing.T) {
	e, _ := newAppStateEnv(t)
	ann := person("ann", viewer(true, "a", "app_1"))
	all := e.report(ann, nil)
	for kind, want := range map[string]string{
		"":           "repository:1 bundle:p/app_1 app_state:p/app_1 app_state:p/app_3",
		KindAppState: "app_state:p/app_1 app_state:p/app_3",
		KindBundle:   "bundle:p/app_1",
	} {
		var got []string
		req := &commonv1.GetStorageUsageRequest{BucketKind: kind, PageSize: 1}
		for range 10 {
			u := e.report(ann, req)
			if !proto.Equal(u.GetFortTotals(), all.GetFortTotals()) || u.GetVisibleLiveBytes() != 111+67+15 {
				t.Errorf("kind %q changes the totals: %v", kind, u)
			}
			got = append(got, buckets(u))
			if req.PageToken = u.GetNextPageToken(); req.PageToken == "" {
				break
			}
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("kind %q = %s, want %s", kind, s, want)
		}
	}

	req := &commonv1.GetStorageUsageRequest{BucketKind: KindAppState, PageSize: 1}
	req.PageToken = e.report(ann, req).GetNextPageToken()
	if _, err := e.svc.Report(t.Context(), person("bob", viewer(true)), req); !errors.Is(err, ErrInvalid) {
		t.Errorf("ann's token as bob: %v", err)
	}
	req.BucketKind = ""
	if _, err := e.svc.Report(t.Context(), ann, req); !errors.Is(err, ErrInvalid) {
		t.Errorf("token for another kind: %v", err)
	}
}

func TestAppStateUnavailable(t *testing.T) {
	broken := errors.New("database is down")
	for name, fail := range map[string]func(e *env, s *fakeAppState){
		"folder": func(_ *env, s *fakeAppState) { s.usage.Unavailable, s.usage.Pending = true, nil },
		// Who has app state is known from the count before.
		"database": func(e *env, s *fakeAppState) {
			e.report(viewer(true), nil)
			s.err = broken
			e.clock = e.clock.Add(freshFor)
			e.report(viewer(true), nil)
			e.clock = e.clock.Add(freshFor) // also if it fails again
		},
	} {
		t.Run(name, func(t *testing.T) {
			healthy, _ := newAppStateEnv(t)
			e, state := newAppStateEnv(t)
			fail(e, state)
			// Those without app state get the same answer as always, on each page.
			for _, v := range []Viewer{viewer(false, "a", "b", "app_1"), person("cat", viewer(false, "a", "b", "app_1"))} {
				want := healthy.report(v, nil)
				got := e.report(v, nil)
				got.AsOf = want.AsOf
				if !proto.Equal(got, want) || got.GetIncomplete() {
					t.Errorf("report = %v\nwant %v", got, want)
				}
				req := &commonv1.GetStorageUsageRequest{PageSize: 2}
				want, got = healthy.report(v, req), e.report(v, req)
				if ids(got) != ids(want) || got.GetNextPageToken() == "" {
					t.Errorf("page = %v, want %v", got, want)
				}
			}

			u := e.report(person("ann", viewer(false, "a")), nil)
			if !u.GetIncomplete() || u.GetIncompleteReason() != unavailable || u.VisibleLiveBytes != nil ||
				buckets(u) != "repository:1 app_state:p/app_1 app_state:p/app_3" ||
				slices.ContainsFunc(u.GetBuckets()[1:], func(b *commonv1.StorageBucket) bool { return b.LiveBytes != nil }) {
				t.Errorf("ann's report = %v, want her buckets without sizes", u)
			}

			u = e.report(viewer(true, "a"), nil)
			if tot := u.GetFortTotals(); !u.GetIncomplete() || u.GetIncompleteReason() != unavailable || tot == nil || tot.LiveBytes != nil ||
				tot.PendingGcBytes != nil || tot.GetEstimatedReclaimableBytes() != 7 || u.GetVisibleLiveBytes() != 111 {
				t.Errorf("admin's report = %v, want unknown totals", u)
			}
		})
	}
}

// Without any count it isn't known whether a person has app state.
func TestAppStateNeverCounted(t *testing.T) {
	e, state := newAppStateEnv(t)
	state.err = errors.New("database is down")
	if u := e.report(viewer(false, "a"), nil); u.GetIncomplete() || u.GetVisibleLiveBytes() != 111 {
		t.Errorf("service: %v, want it complete", u)
	}
	if u := e.report(person("ann", viewer(false, "a")), nil); u.GetIncompleteReason() != unavailable || u.VisibleLiveBytes != nil || ids(u) != "1" {
		t.Errorf("person: %v, want it incomplete", u)
	}
	state.err = nil
	e.clock = e.clock.Add(freshFor)
	if u := e.report(person("ann", viewer(true, "a")), nil); u.GetIncomplete() || u.GetVisibleLiveBytes() != 126 {
		t.Errorf("person: %v, want it complete again", u)
	}
}

// Only what waits to be deleted is unknown.
func TestAppStatePendingUnknown(t *testing.T) {
	e, state := newAppStateEnv(t)
	state.usage.Pending = nil
	u := e.report(viewer(true), nil)
	if u.GetIncompleteReason() != unavailable || u.GetFortTotals().PendingGcBytes != nil || u.GetFortTotals().GetLiveBytes() != 808 {
		t.Errorf("admin: %v, want only the pending bytes to be unknown", u)
	}
	if u := e.report(person("ann", viewer(false)), nil); u.GetIncomplete() || u.GetVisibleLiveBytes() != 15 {
		t.Errorf("ann: %v, want it complete", u)
	}
}

func TestAppStateOff(t *testing.T) {
	_, state := newAppStateEnv(t)
	e := newEnv(t, true)
	for _, admin := range []bool{true, false} {
		v := viewer(admin, "a", "app_1")
		if got, want := e.report(person("me", v), nil), e.report(v, nil); !proto.Equal(got, want) || strings.Contains(buckets(got), KindAppState) {
			t.Errorf("report = %v, want %v", got, want)
		}
	}
	if u := e.report(viewer(true), nil); u.GetFortTotals().GetLiveBytes() != 783 || u.GetFortTotals().GetPendingGcBytes() != 3 || state.calls != 0 {
		t.Errorf("report = %v after %d counts of app state", u, state.calls)
	}
}
