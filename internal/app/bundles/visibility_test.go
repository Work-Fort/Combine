package bundles

import (
	"sync"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestVisibility(t *testing.T) {
	onStores(t, func(e *env) {
		live := domain.WebBundleChannel{ProjectID: "prj_1", AppID: "app_1", Channel: "live"}
		beta := live
		beta.Channel = "beta"
		set := func(c domain.WebBundleChannel, value string, revision int64) *domain.WebBundleVisibility {
			t := e.T
			t.Helper()
			v, err := e.svc.SetVisibility(t.Context(), c, value, "sub-ann", "ann")
			if err != nil || v.Visibility != value || v.Revision != revision {
				t.Fatalf("set %s to %s = %+v, %v; want revision %d", c.Channel, value, v, err, revision)
			}
			return v
		}
		open := func(app, digest string, want bool) {
			e.Helper()
			if got, err := e.store.IsWebBundleOpen(e.Context(), "prj_1", app, digest); err != nil || got != want {
				e.Errorf("%s of %s is open = %t, %v; want %t", digest[:8], app, got, err, want)
			}
		}

		v, err := e.svc.Visibility(e.Context(), live)
		if err != nil || v.Visibility != domain.VisibilityTeam || v.Revision != 0 || v.WebBundleChannel != live {
			e.Fatalf("default = %+v, %v", v, err)
		}
		set(live, domain.VisibilityTeam, 0) // nothing to change

		first, second := e.build("job1", commitA, "one"), e.build("job2", commitB, "two")
		tested, never := e.build("job3", commitA, "three"), e.build("job4", commitA, "four")
		e.promote(target(first, "live", 0), 1)
		e.promote(target(second, "live", 1), 2)
		e.promote(target(tested, "beta", 0), 1)
		open("app_1", first.GetDigest(), false)

		// Opens what is and what was promoted on this channel, and nothing else.
		e.advance(time.Minute)
		changed := set(live, domain.VisibilitySignedIn, 1)
		if again := set(live, domain.VisibilitySignedIn, 1); *again != *changed || again.ChangedBy != "sub-ann" || again.ChangedByName != "ann" || time.Since(again.ChangedAt) > 0 {
			e.Errorf("the same again = %+v, want %+v", again, changed)
		}
		e.logged(`"old":"team"`, `"new":"signed_in"`, `"principal":"sub-ann"`, `"app":"app_1"`, `"channel":"live"`)
		open("app_1", first.GetDigest(), true)
		open("app_1", second.GetDigest(), true)
		open("app_1", tested.GetDigest(), false)
		open("app_1", never.GetDigest(), false)
		open("app_2", first.GetDigest(), false)

		set(beta, domain.VisibilitySignedIn, 1)
		open("app_1", tested.GetDigest(), true)
		set(live, domain.VisibilityTeam, 2)
		open("app_1", first.GetDigest(), false)
		open("app_1", tested.GetDigest(), true)

		// An unknown value, from a newer version, opens nothing.
		if err := e.store.CreateWebBundleVisibility(e.Context(), &domain.WebBundleVisibility{WebBundleChannel: beta, Revision: 2, Visibility: "everyone", ChangedAt: time.Now()}); err != nil {
			e.Fatal(err)
		}
		open("app_1", tested.GetDigest(), false)

		// Changes at the same time each get a revision of their own.
		var wg sync.WaitGroup
		for _, value := range []string{domain.VisibilitySignedIn, domain.VisibilityTeam, domain.VisibilitySignedIn, domain.VisibilityTeam} {
			wg.Go(func() {
				if _, err := e.svc.SetVisibility(e.Context(), live, value, "sub-ann", "ann"); err != nil {
					e.Error(err)
				}
			})
		}
		wg.Wait()
	})
}

func TestCheckVisibility(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*combinev1.SetWebBundleVisibilityRequest)
		ok     bool
	}{
		"complete":        {func(*combinev1.SetWebBundleVisibilityRequest) {}, true},
		"team":            {func(r *combinev1.SetWebBundleVisibilityRequest) { r.Visibility = "team" }, true},
		"deprecated ID":   {func(r *combinev1.SetWebBundleVisibilityRequest) { r.AppId, r.GameId = "", "app_1" }, true},
		"two apps":        {func(r *combinev1.SetWebBundleVisibilityRequest) { r.GameId = "app_2" }, false},
		"no app":          {func(r *combinev1.SetWebBundleVisibilityRequest) { r.AppId = "" }, false},
		"no project":      {func(r *combinev1.SetWebBundleVisibilityRequest) { r.ProjectId = "" }, false},
		"no channel":      {func(r *combinev1.SetWebBundleVisibilityRequest) { r.Channel = "" }, false},
		"no visibility":   {func(r *combinev1.SetWebBundleVisibilityRequest) { r.Visibility = "" }, false},
		"unknown setting": {func(r *combinev1.SetWebBundleVisibilityRequest) { r.Visibility = "everyone" }, false},
	} {
		req := &combinev1.SetWebBundleVisibilityRequest{ProjectId: "prj_1", AppId: "app_1", Channel: "live", Visibility: "signed_in"}
		c.change(req)
		channel, err := CheckVisibility(req)
		if !c.ok {
			wantCode(t, err, CodeInvalidRequest)
		} else if err != nil || channel != (domain.WebBundleChannel{ProjectID: "prj_1", AppID: "app_1", Channel: "live"}) {
			t.Errorf("%s = %+v, %v", name, channel, err)
		}
	}
}
