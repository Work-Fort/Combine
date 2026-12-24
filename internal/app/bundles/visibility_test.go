package bundles

import (
	"errors"
	"sync"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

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
			v, err := e.svc.SetVisibility(t.Context(), c, value, "", "sub-ann", "ann")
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

		if _, err := e.svc.SetVisibility(e.Context(), beta, domain.VisibilitySignedIn, domain.ChannelRelease, "sub-ann", "ann"); err != nil {
			e.Fatal(err)
		}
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
				if _, err := e.svc.SetVisibility(e.Context(), live, value, "", "sub-ann", "ann"); err != nil {
					e.Error(err)
				}
			})
		}
		wg.Wait()
	})
}

func TestChannelKind(t *testing.T) {
	const team, signedIn, release, test = domain.VisibilityTeam, domain.VisibilitySignedIn, domain.ChannelRelease, domain.ChannelTest
	onStores(t, func(e *env) {
		channel := func(name string) domain.WebBundleChannel {
			return domain.WebBundleChannel{ProjectID: "prj_1", AppID: "app_1", Channel: name}
		}
		digest := e.build("job1", commitA, "one")
		// is checks the kind in every answer that has it.
		is := func(name, value, kind string, revision int64) {
			e.Helper()
			v, err := e.svc.Visibility(e.Context(), channel(name))
			if err != nil || v.Visibility != value || v.Kind != kind || v.Revision != revision {
				e.Fatalf("%s = %+v, %v; want %s, %s, revision %d", name, v, err, value, kind, revision)
			}
			p, err := e.svc.Promotion(e.Context(), channel(name))
			if err != nil || p.GetKind() != KindToProto(kind) {
				e.Errorf("promotion on %s = %v, %v; want %s", name, p, err, kind)
			}
			own := viewer{own: map[string]bool{"prj_1": true}}
			found, _ := e.promoted(&combinev1.ListPromotedWebBundlesRequest{AllProjects: true, Channel: name}, own)
			if len(found) != 1 || found[0].GetPromotion().GetKind() != KindToProto(kind) {
				e.Errorf("list of %s = %v, want %s", name, found, kind)
			}
			// Repeating the promotion answers with the live one, a stale one
			// carries it in the refusal.
			if p, err := e.svc.Promote(e.Context(), target(digest, name, 0), "flow"); err != nil || p.GetKind() != KindToProto(kind) {
				e.Errorf("promoting on %s = %v, %v; want %s", name, p, err, kind)
			}
			var refused *Error
			if _, err := e.svc.Promote(e.Context(), target(digest, name, 7), "flow"); !errors.As(err, &refused) || refused.Current.GetKind() != KindToProto(kind) {
				e.Errorf("stale promotion on %s = %v, want %s", name, err, kind)
			}
		}
		set := func(name, value, kind string) error {
			_, err := e.svc.SetVisibility(e.Context(), channel(name), value, kind, "sub-ann", "ann")
			return err
		}
		ok := func(err error) {
			e.Helper()
			if err != nil {
				e.Fatal(err)
			}
		}
		e.promote(target(digest, "live", 0), 1)
		e.promote(target(digest, "beta", 0), 1)
		is("live", team, release, 0)
		is("beta", team, test, 0)

		// A test channel can't be opened, by whichever change.
		wantCode(e.T, set("beta", signedIn, ""), CodeTestChannel)
		wantCode(e.T, set("beta", signedIn, test), CodeTestChannel)
		is("beta", team, test, 0)
		ok(set("live", signedIn, ""))
		wantCode(e.T, set("live", signedIn, test), CodeTestChannel)
		is("live", signedIn, release, 1)

		// First back to the team, then test. A request without a kind keeps it.
		ok(set("live", team, ""))
		is("live", team, release, 2)
		ok(set("live", team, test))
		e.logged(`"old_kind":"release"`, `"new_kind":"test"`, `"old":"team"`, `"new":"team"`, `"principal":"sub-ann"`, `"channel":"live"`)
		is("live", team, test, 3)
		ok(set("live", team, ""))
		is("live", team, test, 3)
		wantCode(e.T, set("live", signedIn, ""), CodeTestChannel)
		if v, err := e.store.GetWebBundleVisibility(e.Context(), channel("live")); err != nil || v.Kind != test || v.ChangedBy != "sub-ann" || v.ChangedByName != "ann" {
			e.Errorf("kept change = %+v, %v", v, err)
		}

		// Both at once work in both directions.
		ok(set("beta", signedIn, release))
		is("beta", signedIn, release, 1)
		ok(set("beta", team, test))
		is("beta", team, test, 2)

		// Whichever of two changes at once comes second is refused.
		for range 5 {
			ok(set("beta", team, release))
			var wg sync.WaitGroup
			var opened, closed error
			wg.Go(func() { opened = set("beta", signedIn, "") })
			wg.Go(func() { closed = set("beta", team, test) })
			wg.Wait()
			v, err := e.svc.Visibility(e.Context(), channel("beta"))
			if err != nil || closed != nil || v.Kind != test || v.Visibility != team {
				e.Errorf("after both = %+v, %v; closing: %v", v, err, closed)
			}
			if opened != nil {
				wantCode(e.T, opened, CodeTestChannel)
			}
		}
	})
}

func TestCheckKind(t *testing.T) {
	for body, want := range map[string]string{
		`{}`:             "",
		`{"kind": null}`: "",
		`{"kind": 0}`:    "",
		`{"kind": "WEB_BUNDLE_CHANNEL_KIND_UNSPECIFIED"}`: "",
		`{"kind": "WEB_BUNDLE_CHANNEL_KIND_RELEASE"}`:     "release",
		`{"kind": "WEB_BUNDLE_CHANNEL_KIND_TEST"}`:        "test",
		`{"kind": 2}`:      "test",
		`{"kind": 3}`:      "refused",
		`{"kind": ""}`:     "refused",
		`{"kind": "test"}`: "refused",
		`{"kind": "WEB_BUNDLE_CHANNEL_KIND_TSET"}`:            "refused",
		`{"kind": "WEB_BUNDLE_CHANNEL_KIND_TSET", "Kind": 0}`: "refused",
		`{"k\u0069nd": "WEB_BUNDLE_CHANNEL_KIND_TSET"}`:       "refused",
	} {
		var req combinev1.SetWebBundleVisibilityRequest
		if err := wire.Unmarshal([]byte(body), &req); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if got, err := CheckKind([]byte(body), &req); want == "refused" {
			wantCode(t, err, CodeInvalidRequest)
		} else if err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", body, got, err, want)
		}
	}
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
