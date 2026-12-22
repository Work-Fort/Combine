package bundles

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
)

// list reads every page of the builds of app_1.
func (e *env) list(pageSize int32) (builds []*combinev1.WebBundleBuild, pages int) {
	e.Helper()
	req := &combinev1.ListWebBundleBuildsRequest{ProjectId: "prj_1", AppId: "app_1", PageSize: pageSize}
	for pages < 100 {
		l, err := CheckBuildList(req)
		if err != nil {
			e.Fatal(err)
		}
		resp, err := e.svc.Builds(e.Context(), l)
		if err != nil {
			e.Fatal(err)
		}
		pages++
		builds = append(builds, resp.GetBuilds()...)
		if req.PageToken = resp.GetNextPageToken(); req.PageToken == "" {
			return builds, pages
		}
	}
	e.Fatal("the list does not end")
	return nil, 0
}

func (e *env) listed(builds []*combinev1.WebBundleBuild, want ...*combinev1.WebBundleReceipt) {
	e.Helper()
	if !slices.EqualFunc(builds, want, func(b *combinev1.WebBundleBuild, r *combinev1.WebBundleReceipt) bool {
		return proto.Equal(b.GetReceipt(), r)
	}) {
		e.Errorf("builds = %v, want receipts %v", builds, want)
	}
}

func TestBuildsNewestFirst(t *testing.T) {
	onStores(t, func(e *env) {
		var want []*combinev1.WebBundleReceipt
		for _, job := range []string{"j1", "j2", "j3"} {
			want = append(want, e.buildOf("app_1", job, job))
		}
		// These share an upload time, and the last two a digest.
		tied := []*combinev1.WebBundleReceipt{
			e.build("j4", commitA, "x"), e.build("j5", commitA, "y"), e.build("j7", commitB, "z"), e.build("j6", commitA, "z"),
		}
		e.buildOf("app_2", "j1", "other app")
		all := append(want, tied...)
		slices.SortFunc(all, func(a, b *combinev1.WebBundleReceipt) int {
			if c := b.GetUploadedAt().AsTime().Compare(a.GetUploadedAt().AsTime()); c != 0 {
				return c
			}
			return strings.Compare(a.GetDigest()+a.GetJobId(), b.GetDigest()+b.GetJobId())
		})
		if all[0].GetAppId() != "app_1" || all[0].GetGameId() != "app_1" {
			e.Errorf("receipt = %v, want both IDs", all[0])
		}
		for size, pages := range map[int32]int{0: 1, 1: 7, 2: 4, 3: 3, 7: 1, 1 << 30: 1} {
			builds, n := e.list(size)
			e.listed(builds, all...)
			if n != pages {
				e.Errorf("page size %d: %d pages, want %d", size, n, pages)
			}
		}
	})
}

func TestBuildsPageSizes(t *testing.T) {
	for asked, want := range map[int32]int{0: 50, 1: 1, 500: 500, 501: 500} {
		l, err := CheckBuildList(&combinev1.ListWebBundleBuildsRequest{ProjectId: "prj_1", AppId: "app_1", PageSize: asked})
		if err != nil || l.size != want {
			t.Errorf("page size %d = %d, %v; want %d", asked, l.size, err, want)
		}
	}
}

func TestBuildsLiveChannels(t *testing.T) {
	onStores(t, func(e *env) {
		old := e.buildOf("app_1", "j1", "old")
		cur := e.buildOf("app_1", "j2", "new")
		e.advance(time.Minute)
		// Same content as cur from another commit: not what was promoted.
		twin := e.build("j3", commitB, "new")
		other := e.buildOf("app_2", "j1", "new")
		e.promote(target(old, "live", 0), 1)
		e.promote(target(cur, "live", 1), 2)
		e.promote(target(cur, "beta", 0), 1)
		e.promote(target(old, "alpha", 0), 1)
		e.promote(target(other, "nightly", 0), 1)

		builds, _ := e.list(0)
		e.listed(builds, twin, cur, old)
		for i, want := range [][]string{nil, {"beta", "live"}, {"alpha"}} {
			if got := builds[i].GetLiveChannels(); !slices.Equal(got, want) {
				e.Errorf("build %d is live on %q, want %q", i, got, want)
			}
		}
	})
}

// A build that the cleanup removed is gone, and a token naming it still works.
func TestBuildsAfterCleanup(t *testing.T) {
	onStores(t, func(e *env) {
		first := e.buildOf("app_1", "j1", "one")
		second := e.buildOf("app_1", "j2", "two")
		third := e.buildOf("app_1", "j3", "three")
		e.promote(target(first, "live", 0), 1)
		page := func(token string) *combinev1.ListWebBundleBuildsResponse {
			e.Helper()
			l, err := CheckBuildList(&combinev1.ListWebBundleBuildsRequest{ProjectId: "prj_1", AppId: "app_1", PageSize: 2, PageToken: token})
			if err != nil {
				e.Fatal(err)
			}
			resp, err := e.svc.Builds(e.Context(), l)
			if err != nil {
				e.Fatal(err)
			}
			return resp
		}
		resp := page("")
		e.listed(resp.GetBuilds(), third, second)
		e.keep("1")
		e.cleanup(false, 3, second)
		e.listed(page(resp.GetNextPageToken()).GetBuilds(), first)
		builds, _ := e.list(0)
		e.listed(builds, third, first)
	})
}

func TestBuildsOfUnknownApp(t *testing.T) {
	onStores(t, func(e *env) {
		e.buildOf("app_1", "j1", "one")
		for _, l := range []BuildList{{ProjectID: "prj_1", AppID: "app_2", size: 1}, {ProjectID: "prj_2", AppID: "app_1", size: 1}} {
			_, err := e.svc.Builds(e.Context(), l)
			wantCode(e, err, CodeNotFound)
		}
	})
}

func TestCheckBuildList(t *testing.T) {
	encode := base64.RawURLEncoding.EncodeToString
	good := pageToken(&domain.WebBundleReceipt{
		WebBundleJob: domain.WebBundleJob{JobID: "j1"}, Digest: sum("x"), UploadedAt: time.Unix(5, 0),
	})
	for name, change := range map[string]func(*combinev1.ListWebBundleBuildsRequest){
		"":              func(r *combinev1.ListWebBundleBuildsRequest) { r.PageToken = good },
		"same IDs":      func(r *combinev1.ListWebBundleBuildsRequest) { r.GameId = "app_1" },
		"different IDs": func(r *combinev1.ListWebBundleBuildsRequest) { r.GameId = "app_2" },
		"bad app":       func(r *combinev1.ListWebBundleBuildsRequest) { r.AppId = "../x" },
		"bad project":   func(r *combinev1.ListWebBundleBuildsRequest) { r.ProjectId = "*" },
		"negative size": func(r *combinev1.ListWebBundleBuildsRequest) { r.PageSize = -1 },
		"not base64":    func(r *combinev1.ListWebBundleBuildsRequest) { r.PageToken = "!" },
		"cut off token": func(r *combinev1.ListWebBundleBuildsRequest) { r.PageToken = good[:len(good)/2] },
		"no time":       func(r *combinev1.ListWebBundleBuildsRequest) { r.PageToken = encode([]byte("x " + sum("x") + " j1")) },
		"NUL in the job": func(r *combinev1.ListWebBundleBuildsRequest) {
			r.PageToken = encode([]byte("5 " + sum("x") + " j\x00"))
		},
	} {
		req := &combinev1.ListWebBundleBuildsRequest{ProjectId: "prj_1", AppId: "app_1"}
		change(req)
		_, err := CheckBuildList(req)
		if name == "" || name == "same IDs" {
			if err != nil {
				t.Errorf("%q: %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		wantCode(t, err, CodeInvalidRequest)
	}
}
