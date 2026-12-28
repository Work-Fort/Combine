package bundles

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
)

var live = domain.WebBundleChannel{ProjectID: "prj_1", AppID: "app_1", Channel: "live"}

// build uploads a build of app_1 and returns its receipt.
func (e *env) build(job, commit string, contents ...string) *combinev1.WebBundleReceipt {
	e.Helper()
	req := request(job, commit, bundle(contents...))
	req.AppId, req.GameId = "app_1", ""
	up := e.begin(req)
	for _, c := range contents {
		e.put(up.GetUploadId(), c)
	}
	return e.complete(up.GetUploadId())
}

func target(r *combinev1.WebBundleReceipt, channel string, prior int64) *combinev1.WebBundleReleaseTarget {
	return &combinev1.WebBundleReleaseTarget{
		ProjectId: r.GetProjectId(), AppId: r.GetAppId(), Channel: channel,
		SourceSha: r.GetSourceSha(), Digest: r.GetDigest(), ExpectedPriorRevision: &prior,
	}
}

func (e *env) promote(t *combinev1.WebBundleReleaseTarget, revision int64) *combinev1.WebBundlePromotion {
	e.Helper()
	p, err := e.svc.Promote(e.Context(), t, "flow")
	if err != nil {
		e.Fatalf("promote: %v", err)
	}
	if p.GetRevision() != revision || p.GetSourceSha() != t.GetSourceSha() || p.GetDigest() != t.GetDigest() || p.GetChannel() != t.GetChannel() {
		e.Errorf("promotion = %v, want revision %d of %v", p, revision, t)
	}
	return p
}

func (e *env) stale(t *combinev1.WebBundleReleaseTarget, current *combinev1.WebBundlePromotion) {
	e.Helper()
	_, err := e.svc.Promote(e.Context(), t, "flow")
	wantCode(e, err, CodeStaleRevision)
	var refused *Error
	if errors.As(err, &refused) && !proto.Equal(refused.Current, current) {
		e.Errorf("current promotion = %v, want %v", refused.Current, current)
	}
}

func (e *env) live(want *combinev1.WebBundlePromotion) {
	e.Helper()
	if got, err := e.svc.Promotion(e.Context(), live); err != nil || !proto.Equal(got, want) {
		e.Errorf("live = %v, %v; want %v", got, err, want)
	}
}

func TestPromoteAndRollBack(t *testing.T) {
	onStores(t, func(e *env) {
		a, b := e.build("job1", commitA, "one"), e.build("job2", commitB, "two")
		_, err := e.svc.Promotion(e.Context(), live)
		wantCode(e, err, CodeNotPromoted)
		e.stale(target(a, "live", 1), nil)

		first := e.promote(target(a, "live", 0), 1)
		e.live(first)
		// The same request again is no new revision and keeps its time.
		e.advance(time.Minute)
		if again := e.promote(target(a, "live", 0), 1); !proto.Equal(again, first) {
			t.Errorf("repeated = %v, want %v", again, first)
		}
		e.stale(target(b, "live", 0), first)
		e.stale(target(b, "live", 2), first)
		e.live(first)

		second := e.promote(target(b, "live", 1), 2)
		// The request behind an older revision is stale by now.
		e.stale(target(a, "live", 0), second)
		// Another channel starts by itself.
		e.promote(target(b, "preview", 0), 1)
		e.live(second)

		// Rolling back is the same call.
		back := e.promote(target(a, "live", 2), 3)
		e.live(back)
		e.stale(target(b, "live", 1), back)

		// Every revision is kept, and none can be written twice.
		for revision := range int64(3) {
			err := e.store.CreateWebBundlePromotion(e.Context(), &domain.WebBundlePromotion{
				WebBundleChannel: live, Revision: revision + 1, SourceSHA: commitA, Digest: a.GetDigest(), PromotedAt: e.clock,
			})
			if !errors.Is(err, domain.ErrAlreadyExists) {
				t.Errorf("revision %d: %v, want ErrAlreadyExists", revision+1, err)
			}
		}
		if p, err := e.store.GetWebBundlePromotion(e.Context(), live); err != nil || p.PromotedBy != "flow" {
			t.Errorf("stored = %+v, %v", p, err)
		}
	})
}

// Two commits can build the same files. They are still two builds.
func TestPromoteSameDigestOtherCommit(t *testing.T) {
	onStores(t, func(e *env) {
		a, b := e.build("job1", commitA, "same"), e.build("job2", commitB, "same")
		if a.GetDigest() != b.GetDigest() {
			t.Fatal("the digests differ")
		}
		first := e.promote(target(a, "live", 0), 1)
		e.stale(target(b, "live", 0), first)
		e.promote(target(b, "live", 1), 2)
	})
}

func TestPromoteNeedsReceipt(t *testing.T) {
	onStores(t, func(e *env) {
		a, b := e.build("job1", commitA, "one"), e.build("job2", commitB, "two")
		// Begun, but never completed.
		open := request("job3", commitA, bundle("three"))
		open.AppId, open.GameId = "app_1", ""
		e.begin(open)
		for name, change := range map[string]func(*combinev1.WebBundleReleaseTarget){
			"project":        func(r *combinev1.WebBundleReleaseTarget) { r.ProjectId = "prj_2" },
			"app":            func(r *combinev1.WebBundleReleaseTarget) { r.AppId = "app_2" },
			"source SHA":     func(r *combinev1.WebBundleReleaseTarget) { r.SourceSha = b.GetSourceSha() },
			"digest":         func(r *combinev1.WebBundleReleaseTarget) { r.Digest = b.GetDigest() },
			"unknown digest": func(r *combinev1.WebBundleReleaseTarget) { r.Digest = sum("x") },
			"unfinished":     func(r *combinev1.WebBundleReleaseTarget) { r.Digest = Digest(open.GetManifest()) },
		} {
			r := target(a, "live", 0)
			change(r)
			if _, err := e.svc.Promote(e.Context(), r, "flow"); err == nil {
				t.Errorf("%s: promoted", name)
			} else {
				wantCode(e, err, CodeNoReceipt)
			}
		}
		_, err := e.svc.Promotion(e.Context(), live)
		wantCode(e, err, CodeNotPromoted)
	})
}

// A build whose files are gone, as after a restore, can't go live until it is
// uploaded again. What is live already stays live.
func TestPromoteNeedsFiles(t *testing.T) {
	for name, damage := range map[string]func(path string) error{
		"missing":    os.Remove,
		"wrong size": func(path string) error { return os.Truncate(path, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			onStores(t, func(e *env) {
				a, b := e.build("job1", commitA, "one", "shared"), e.build("job2", commitB, "two", "shared")
				first := e.promote(target(a, "live", 0), 1)
				lose := func(content string) {
					e.Helper()
					if err := damage(e.disk.ObjectPath("prj_1", sum(content))); err != nil {
						e.Fatal(err)
					}
				}
				refused := func(r *combinev1.WebBundleReleaseTarget) {
					e.Helper()
					_, err := e.svc.Promote(e.Context(), r, "flow")
					wantCode(e, err, CodeNoReceipt)
					if err != nil && !strings.Contains(err.Error(), "1 of 2 files of this build are missing or damaged; upload the build again with a new job") {
						e.Errorf("message = %v", err)
					}
				}

				lose("two")
				refused(target(b, "live", 1))
				refused(target(b, "preview", 0))
				e.live(first)
				// A stale request still learns what is live.
				e.stale(target(b, "live", 0), first)

				// The live build lost a file too: it stays live, and repeating its
				// promotion still succeeds.
				lose("one")
				if again := e.promote(target(a, "live", 0), 1); !proto.Equal(again, first) {
					e.Errorf("repeated = %v, want %v", again, first)
				}
				refused(target(a, "live", 1))
				e.live(first)

				// Doing what the message says helps.
				req := request("job3", commitB, bundle("two", "shared"))
				req.AppId, req.GameId = "app_1", ""
				up := e.begin(req)
				e.missing(up, "two")
				e.put(up.GetUploadId(), "two")
				e.complete(up.GetUploadId())
				e.live(e.promote(target(b, "live", 1), 2))
			})
		})
	}
}

// Of several promotions that expect the same revision, one wins.
func TestPromoteConcurrently(t *testing.T) {
	onStores(t, func(e *env) {
		builds := []*combinev1.WebBundleReceipt{
			e.build("job1", commitA, "one"), e.build("job2", commitB, "two"), e.build("job3", commitA, "three"), e.build("job4", commitB, "four"),
		}
		errs := make([]error, len(builds))
		var wg sync.WaitGroup
		for i, b := range builds {
			wg.Go(func() { _, errs[i] = e.svc.Promote(e.Context(), target(b, "live", 0), "flow") })
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else {
				wantCode(e, err, CodeStaleRevision)
			}
		}
		if p, err := e.svc.Promotion(e.Context(), live); won != 1 || err != nil || p.GetRevision() != 1 {
			t.Errorf("%d promotions won; live = %v, %v", won, p, err)
		}
	})
}

func TestJobConflictCarriesReceipt(t *testing.T) {
	onStores(t, func(e *env) {
		receipt := e.build("job1", commitA, "one")
		next := request("job1", commitA, bundle("two"))
		next.AppId, next.GameId = "app_1", ""
		_, err := e.svc.Begin(e.Context(), "nexus", next)
		wantCode(e, err, CodeJobConflict)
		var refused *Error
		if errors.As(err, &refused) && !proto.Equal(refused.Receipt, receipt) {
			t.Errorf("existing receipt = %v, want %v", refused.Receipt, receipt)
		}
	})
}

// Clients that only know game_id reach the same channel, and answers name the
// app only in app_id.
func TestPromoteWithDeprecatedID(t *testing.T) {
	onStores(t, func(e *env) {
		old := target(e.build("job1", commitA, "one"), "live", 0)
		old.AppId, old.GameId = "", old.AppId
		p := e.promote(old, 1)
		if p.GetAppId() != "app_1" || p.GetGameId() != "" {
			t.Errorf("promotion = %v", p)
		}
		e.live(p)
	})
}

func TestCheckRelease(t *testing.T) {
	valid := func() *combinev1.WebBundleReleaseTarget {
		return target(&combinev1.WebBundleReceipt{ProjectId: "prj_1", AppId: "app_1", SourceSha: commitA, Digest: sum("x")}, "live", 0)
	}
	for name, ids := range map[string][2]string{"app_id": {"app_1", ""}, "only game_id": {"", "app_1"}, "both": {"app_1", "app_1"}} {
		r := valid()
		r.AppId, r.GameId = ids[0], ids[1]
		if channel, err := CheckRelease(r); err != nil || channel != live {
			t.Errorf("%s: %+v, %v", name, channel, err)
		}
	}
	negative := int64(-1)
	for name, change := range map[string]func(*combinev1.WebBundleReleaseTarget){
		"project":           func(r *combinev1.WebBundleReleaseTarget) { r.ProjectId = "a/b" },
		"no app":            func(r *combinev1.WebBundleReleaseTarget) { r.AppId = "" },
		"different IDs":     func(r *combinev1.WebBundleReleaseTarget) { r.GameId = "app_2" },
		"no channel":        func(r *combinev1.WebBundleReleaseTarget) { r.Channel = "" },
		"upper case":        func(r *combinev1.WebBundleReleaseTarget) { r.Channel = "Live" },
		"short SHA":         func(r *combinev1.WebBundleReleaseTarget) { r.SourceSha = commitA[:7] },
		"digest":            func(r *combinev1.WebBundleReleaseTarget) { r.Digest = "x" },
		"no revision":       func(r *combinev1.WebBundleReleaseTarget) { r.ExpectedPriorRevision = nil },
		"negative revision": func(r *combinev1.WebBundleReleaseTarget) { r.ExpectedPriorRevision = &negative },
	} {
		r := valid()
		change(r)
		if _, err := CheckRelease(r); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			wantCode(t, err, CodeInvalidRequest)
		}
	}
	_, err := CheckRelease(nil)
	wantCode(t, err, CodeInvalidRequest)
}
