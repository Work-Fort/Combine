package storageusage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
)

type fakeStore struct {
	repos []*domain.Repo
	lfs   map[int64]int64
	uses  []domain.WebBundleObjectUse
	err   error
}

func (f *fakeStore) ListRepos(context.Context) ([]*domain.Repo, error) { return f.repos, nil }

func (f *fakeStore) LFSUsage(context.Context) (map[int64]int64, error) { return f.lfs, f.err }

func (f *fakeStore) EachWebBundleObjectUse(_ context.Context, _ int, _ time.Time, fn func(domain.WebBundleObjectUse) error) error {
	for _, u := range f.uses {
		if err := fn(u); err != nil {
			return err
		}
	}
	return nil
}

// fakeSizes has the sizes of repositories. Others can't be read.
type fakeSizes map[string]int64

func (f fakeSizes) Size(_ context.Context, name string) (int64, error) {
	if n, ok := f[name]; ok {
		return n, nil
	}
	return 0, fs.ErrPermission
}

type env struct {
	*testing.T
	store *fakeStore
	sizes fakeSizes
	svc   *Service
	clock time.Time
}

// newEnv has the repositories a (100 and 11 in LFS), b (200) and hidden (400), and
// the apps app_1 and app_2, which share a file of 40 bytes if shared is set.
func newEnv(t *testing.T, shared bool) *env {
	e := &env{T: t, clock: time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)}
	e.store = &fakeStore{
		repos: []*domain.Repo{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}, {ID: 3, Name: "hidden"}},
		lfs:   map[int64]int64{1: 11},
		uses: []domain.WebBundleObjectUse{
			{ProjectID: "p", SHA256: "1", Size: 20, AppID: "app_1", Kept: true},
			{ProjectID: "p", SHA256: "2", Size: 40, AppID: "app_1"},
			{ProjectID: "p", SHA256: "3", Size: 7, AppID: "app_1"},
			{ProjectID: "p", SHA256: "4", Size: 5, AppID: "app_2", Kept: true},
			{ProjectID: "p", SHA256: "5", Size: 3},
		},
	}
	if shared {
		e.store.uses = slices.Insert(e.store.uses, 2, domain.WebBundleObjectUse{ProjectID: "p", SHA256: "2", Size: 40, AppID: "app_2", Kept: true})
	}
	e.sizes = fakeSizes{"a": 100, "b": 200, "hidden": 400}
	e.svc = New(t.Context(), e.store, e.sizes, func(context.Context) (int, error) { return 1, nil }, log.New(io.Discard))
	e.svc.now = func() time.Time { return e.clock }
	return e
}

func viewer(admin bool, reads ...string) Viewer {
	return Viewer{
		ID: "me", ServiceAdmin: admin,
		ReadsRepo: func(name string) bool { return slices.Contains(reads, name) },
		ReadsApp:  func(a App) bool { return slices.Contains(reads, a.ID) },
	}
}

func (e *env) report(v Viewer, req *commonv1.GetStorageUsageRequest) *commonv1.StorageUsage {
	e.Helper()
	u, err := e.svc.Report(e.Context(), v, req)
	if err != nil {
		e.Fatal(err)
	}
	return u
}

func ids(u *commonv1.StorageUsage) string {
	var out []string
	for _, b := range u.GetBuckets() {
		out = append(out, b.GetId())
	}
	return strings.Join(out, " ")
}

func bucket(t *testing.T, u *commonv1.StorageUsage, id string) *commonv1.StorageBucket {
	t.Helper()
	for _, b := range u.GetBuckets() {
		if b.GetId() == id {
			return b
		}
	}
	t.Fatalf("no bucket %s in %v", id, u)
	return nil
}

func TestAdminReport(t *testing.T) {
	e := newEnv(t, true)
	u := e.report(viewer(true, "a", "b", "hidden", "app_1", "app_2"), nil)
	want := &commonv1.StorageTotals{
		LiveBytes: proto.Int64(711 + 72), EstimatedReclaimableBytes: proto.Int64(7), PendingGcBytes: proto.Int64(3),
	}
	if !proto.Equal(u.GetFortTotals(), want) || u.GetFortTotalsWithheld() || u.GetIncomplete() || u.GetVisibleLiveBytes() != 783 {
		t.Errorf("report = %v, want totals %v", u, want)
	}
	if got := ids(u); got != "3 2 1 p/app_1 p/app_2" {
		t.Errorf("buckets = %s", got)
	}
	if b := bucket(t, u, "p/app_2"); b.GetLiveBytes() != 45 || b.EstimatedReclaimableBytes == nil || b.GetEstimatedReclaimableBytes() != 0 {
		t.Errorf("app_2 = %v, want 45 with a known 0 to reclaim", b)
	}
	if b := bucket(t, u, "1"); b.GetKind() != KindRepository || b.GetName() != "a" || b.GetLiveBytes() != 111 {
		t.Errorf("repository a = %v", b)
	}
}

// The same answer with and without a file that a hidden app shares.
func TestHiddenReferencesLeaveNoTrace(t *testing.T) {
	scoped := viewer(false, "a", "app_1")
	with, without := newEnv(t, true).report(scoped, nil), newEnv(t, false).report(scoped, nil)
	if !proto.Equal(with, without) {
		t.Errorf("with a hidden reference %v\nwithout %v", with, without)
	}
	if !with.GetFortTotalsWithheld() || with.GetFortTotals() != nil || with.GetVisibleLiveBytes() != 111+67 || ids(with) != "1 p/app_1" {
		t.Errorf("report = %v", with)
	}
	for _, b := range with.GetBuckets() {
		if b.EstimatedReclaimableBytes != nil {
			t.Errorf("a scoped caller learns what can be reclaimed: %v", b)
		}
	}

	admin := viewer(true, "app_1")
	for shared, want := range map[bool]int64{true: 7, false: 47} {
		if b := bucket(t, newEnv(t, shared).report(admin, nil), "p/app_1"); b.EstimatedReclaimableBytes == nil || b.GetEstimatedReclaimableBytes() != want {
			t.Errorf("shared %t: %v, want %d to reclaim", shared, b, want)
		}
	}
}

func TestUnreadableRepositoryIsIncomplete(t *testing.T) {
	e := newEnv(t, true)
	delete(e.sizes, "hidden")
	const unavailable = commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_STORAGE_UNAVAILABLE

	u := e.report(viewer(true, "a", "hidden"), nil)
	if !u.GetIncomplete() || u.GetIncompleteReason() != unavailable || u.GetFortTotals().LiveBytes != nil || u.VisibleLiveBytes != nil {
		t.Errorf("report = %v, want unknown live bytes", u)
	}
	if u.GetFortTotals().GetPendingGcBytes() != 3 || ids(u) != "1 3" || bucket(t, u, "3").LiveBytes != nil {
		t.Errorf("report = %v, want the known counts, and the unknown bucket last", u)
	}
	// Totals are unknown also if the admin can't see why.
	if u := e.report(viewer(true, "a"), nil); !u.GetIncomplete() || u.GetVisibleLiveBytes() != 111 {
		t.Errorf("report = %v", u)
	}
	// Nothing tells others of a bucket that they can't see.
	if u := e.report(viewer(false, "a"), nil); u.GetIncomplete() || u.GetIncompleteReason() != 0 || u.GetVisibleLiveBytes() != 111 {
		t.Errorf("report = %v, want it complete", u)
	}
}

func TestUnknownCleanup(t *testing.T) {
	e := newEnv(t, true)
	e.svc.keep = func(context.Context) (int, error) { return 0, errors.New("bad setting") }
	u := e.report(viewer(true, "app_1"), nil)
	if u.GetIncomplete() || u.GetFortTotals().LiveBytes == nil || u.GetFortTotals().EstimatedReclaimableBytes != nil ||
		bucket(t, u, "p/app_1").EstimatedReclaimableBytes != nil {
		t.Errorf("report = %v, want no estimates", u)
	}
}

func TestPagesAndKinds(t *testing.T) {
	e := newEnv(t, true)
	v := viewer(true, "a", "b", "hidden", "app_1", "app_2")
	for kind, want := range map[string]string{
		"": "3 2 1 p/app_1 p/app_2", KindRepository: "3 2 1", KindBundle: "p/app_1 p/app_2", "channel": "",
	} {
		all := e.report(v, nil)
		var got []string
		req := &commonv1.GetStorageUsageRequest{BucketKind: kind, PageSize: 2}
		for {
			u := e.report(v, req)
			if !proto.Equal(u.GetFortTotals(), all.GetFortTotals()) || u.GetVisibleLiveBytes() != all.GetVisibleLiveBytes() {
				t.Errorf("kind %q changes the totals: %v", kind, u)
			}
			if len(u.GetBuckets()) > 2 {
				t.Errorf("%d buckets on a page of 2", len(u.GetBuckets()))
			}
			if s := ids(u); s != "" {
				got = append(got, s)
			}
			if req.PageToken = u.GetNextPageToken(); req.PageToken == "" {
				break
			}
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("kind %q = %s, want %s", kind, s, want)
		}
	}
}

func TestPageTokenIsBound(t *testing.T) {
	e := newEnv(t, true)
	v := viewer(false, "a", "b")
	token := e.report(v, &commonv1.GetStorageUsageRequest{BucketKind: KindRepository, PageSize: 1}).GetNextPageToken()
	other := v
	other.ID = "you"
	restarted := newEnv(t, true)
	flipped := []byte(token)
	flipped[len(flipped)/2] ^= 1
	for name, c := range map[string]struct {
		e     *env
		v     Viewer
		kind  string
		token string
		ok    bool
	}{
		"same":         {e, v, KindRepository, token, true},
		"other caller": {e, other, KindRepository, token, false},
		"other kind":   {e, v, KindBundle, token, false},
		"no kind":      {e, v, "", token, false},
		"other key":    {restarted, v, KindRepository, token, false},
		"changed":      {e, v, KindRepository, string(flipped), false},
		"cut":          {e, v, KindRepository, token[:20], false},
		"not a token":  {e, v, KindRepository, "???", false},
	} {
		_, err := c.e.svc.Report(t.Context(), c.v, &commonv1.GetStorageUsageRequest{BucketKind: c.kind, PageToken: c.token})
		if c.ok != (err == nil) || !c.ok && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ok %t", name, err, c.ok)
		}
	}
	if _, err := e.svc.Report(t.Context(), v, &commonv1.GetStorageUsageRequest{PageSize: -1}); !errors.Is(err, ErrInvalid) {
		t.Errorf("negative page_size: %v", err)
	}
}

func TestCountsAreReusedThenStale(t *testing.T) {
	e := newEnv(t, true)
	v := viewer(true, "a", "b")
	first := e.report(v, nil)
	e.sizes["a"] = 1000
	e.clock = e.clock.Add(freshFor - 1)
	if u := e.report(v, nil); !proto.Equal(u, first) {
		t.Errorf("report = %v, want the first count again", u)
	}
	// Rights and names are those of now.
	e.store.repos = []*domain.Repo{{ID: 1, Name: "secret"}, {ID: 2, Name: "b"}}
	if u := e.report(v, nil); ids(u) != "2" || u.GetVisibleLiveBytes() != 200 {
		t.Errorf("report = %v, want only b", u)
	}
	e.store.repos[0].Name = "a"
	e.clock = e.clock.Add(1)
	if u := e.report(v, nil); bucket(t, u, "1").GetLiveBytes() != 1011 || !u.GetAsOf().AsTime().Equal(e.clock) {
		t.Errorf("report = %v, want a new count", u)
	}

	e.store.err = errors.New("database is gone")
	e.clock = e.clock.Add(staleAfter)
	if u := e.report(v, nil); u.GetIncomplete() {
		t.Errorf("report = %v, want the last count", u)
	}
	e.clock = e.clock.Add(1)
	u := e.report(v, nil)
	if !u.GetIncomplete() || u.GetIncompleteReason() != commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_STALE || u.GetFortTotals().LiveBytes == nil {
		t.Errorf("report = %v, want it stale", u)
	}
}

func TestFirstCount(t *testing.T) {
	e := newEnv(t, true)
	e.store.err = errors.New("database is gone")
	if _, err := e.svc.Report(t.Context(), viewer(true), nil); !errors.Is(err, e.store.err) {
		t.Errorf("report without any count: %v", err)
	}
	e.store.err = nil

	release := make(chan struct{})
	e.svc.keep = func(context.Context) (int, error) { <-release; return 1, nil }
	e.svc.wait = time.Millisecond
	for _, admin := range []bool{true, false} {
		u := e.report(viewer(admin, "a"), nil)
		if !u.GetIncomplete() || u.GetIncompleteReason() != commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_COUNTING ||
			u.GetFortTotals() != nil || u.VisibleLiveBytes != nil || u.GetFortTotalsWithheld() == admin || !u.GetAsOf().IsValid() {
			t.Errorf("admin %t: %v, want it to be counting", admin, u)
		}
	}
	close(release)
	e.svc.wait = time.Minute
	if u := e.report(viewer(true, "a"), nil); u.GetIncomplete() {
		t.Errorf("report = %v, want the finished count", u)
	}
}
