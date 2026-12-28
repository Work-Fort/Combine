package web

import (
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

func TestBundleVisibilityAPI(t *testing.T) {
	st := openTestStore(t)
	member := func(name string) domain.TeamMember {
		return domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-" + name}, Username: name}
	}
	// adm is in the team that owns prj_1, boss in another. bot is no person,
	// whatever the directory says.
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{
		{ID: "t1", Slug: "red", Projects: []domain.TeamProject{{ID: "prj_1", Name: "One"}}, Members: []domain.TeamMember{member("adm"), member("bot")}},
		{ID: "t2", Slug: "blue", Projects: []domain.TeamProject{{ID: "prj_2", Name: "Two"}}, Members: []domain.TeamMember{member("boss")}},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	router := newPolicyRouter(t, st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true}, backend.BackendConfig{}, log.New(io.Discard))
	do := func(want int, caller, method, path, body string, into proto.Message, headers ...string) string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+caller)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Add(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		wantNoGameID(t, w.Body.String())
		if w.Code != want {
			t.Errorf("%s %s %s %v = %d, want %d: %s", caller, method, path, headers, w.Code, want, w.Body)
		} else if into != nil {
			if err := wire.Unmarshal(w.Body.Bytes(), into); err != nil {
				t.Errorf("%s: %v", w.Body, err)
			}
		}
		return w.Body.String()
	}
	do(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:*", "principals": ["root"], "capabilities": ["bundle:upload"]},
		{"repo": "bundle:*", "principals": ["root", "ops"], "capabilities": ["bundle:promote"]},
		{"repo": "bundle:*", "principals": ["bot"], "capabilities": ["bundle:read"]},
		{"repo": "*", "principals": ["bot"], "capabilities": ["bundle:act-for-user"]}
	]}`, nil)

	const image = "\x89PNG\r\n\x1a\ncover"
	upload := func(job string) string {
		t.Helper()
		req := bundleRequest("prj_1", "", job, "page "+job, image)
		req.AppId = "app_1"
		req.Manifest.Files[1].MediaType = "image/png"
		req.Manifest.Launch.Cover = "f1"
		var up combinev1.BeginWebBundleUploadResponse
		do(200, "root", "POST", "/bundles/uploads", mustWire(t, req), &up)
		for _, sha := range up.GetMissingSha256() {
			content := image
			if sha != bundleSum(image) {
				content = "page " + job
			}
			do(200, "root", "PUT", "/bundles/uploads/"+up.GetUploadId()+"/files/"+sha, content, nil)
		}
		var done combinev1.CompleteWebBundleUploadResponse
		do(200, "root", "POST", "/bundles/uploads/"+up.GetUploadId()+"/complete", "", &done)
		return done.GetReceipt().GetDigest()
	}
	promote := func(digest, channel string, prior int64) {
		t.Helper()
		do(200, "root", "POST", "/bundles/promotions", mustWire(t, &combinev1.PromoteWebBundleRequest{Target: &combinev1.WebBundleReleaseTarget{
			ProjectId: "prj_1", AppId: "app_1", Channel: channel, Digest: digest, ExpectedPriorRevision: &prior,
			SourceSha: bundleRequest("", "", "").GetSourceSha(),
		}}), nil)
	}
	older, newer, tested, never := upload("j1"), upload("j2"), upload("j3"), upload("j4")
	promote(older, "live", 0)
	promote(newer, "live", 1)
	promote(tested, "beta", 0)

	// opens checks what boss, who is in another team, may open through every
	// route, and that adm may always open everything.
	opens := func(step string, want map[string]bool) {
		t.Helper()
		for name, digest := range map[string]string{"older": older, "newer": newer, "tested": tested, "never": never} {
			status := 404
			if want[name] {
				status = 200
			}
			build := "/prj_1/app_1/" + digest
			for user, status := range map[string]int{"boss": status, "adm": 200} {
				do(status, user, "GET", "/bundles/covers"+build, "", nil)
				do(status, "bot", "GET", "/bundles/manifests"+build, "", nil, userSubjectHeader, "sub-"+user)
				do(status, "bot", "GET", "/bundles/files"+build+"/f0", "", nil, userSubjectHeader, "sub-"+user)
			}
			do(401, "nobody", "GET", "/bundles/covers"+build, "", nil)
			do(400, "bot", "GET", "/bundles/files"+build+"/f0", "", nil, userSubjectHeader, "")
		}
		if t.Failed() {
			t.Fatalf("after: %s", step)
		}
	}
	const visibility = "/bundles/visibility"
	const live, beta = "/prj_1/app_1/live", "/prj_1/app_1/beta"
	body := func(channel, value string) string {
		return mustWire(t, &combinev1.SetWebBundleVisibilityRequest{ProjectId: "prj_1", AppId: "app_1", Channel: channel, Visibility: value})
	}
	const release, test = combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_RELEASE, combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_TEST
	kindBody := func(channel, value, kind string) string {
		return fmt.Sprintf(`{"project_id": "prj_1", "app_id": "app_1", "channel": %q, "visibility": %q, "kind": %q}`, channel, value, kind)
	}
	// kinds checks the kind in every answer about a channel that has one.
	kinds := func(path string, want combinev1.WebBundleChannelKind) {
		t.Helper()
		var v combinev1.GetWebBundleVisibilityResponse
		var p combinev1.WebBundlePromotion
		var list combinev1.ListPromotedWebBundlesResponse
		do(200, "adm", "GET", visibility+path, "", &v)
		do(200, "adm", "GET", "/bundles/promotions"+path, "", &p)
		do(200, "adm", "POST", "/bundles/promoted", mustWire(t, &combinev1.ListPromotedWebBundlesRequest{AllProjects: true, Channel: p.GetChannel()}), &list)
		if len(list.GetBundles()) != 1 {
			t.Fatalf("list of %s = %v", path, &list)
		}
		if a, b, c := v.GetVisibility().GetKind(), p.GetKind(), list.GetBundles()[0].GetPromotion().GetKind(); a != want || b != want || c != want {
			t.Errorf("kind of %s = %v, %v, %v; want %v", path, a, b, c, want)
		}
	}
	opens("nothing set", nil)
	kinds(live, release)
	kinds(beta, test)

	// By default only the team sees a channel. Whoever promotes sees it too.
	var got combinev1.GetWebBundleVisibilityResponse
	do(200, "adm", "GET", visibility+live, "", &got)
	if v := got.GetVisibility(); v.GetVisibility() != "team" || !v.GetCanChange() || v.GetUpdatedBy() != nil || v.GetUpdatedAt() != nil || v.GetAppId() != "app_1" || v.GetGameId() != "" || v.GetChannel() != "live" {
		t.Errorf("default = %v", v)
	}
	if do(200, "ops", "GET", visibility+live, "", &got); got.GetVisibility().GetCanChange() {
		t.Error("a promoter may change the setting")
	}
	for _, path := range []string{visibility + live, "/bundles/promotions" + live} {
		do(403, "boss", "GET", path, "", nil)
		do(403, "bot", "GET", path, "", nil)
		do(404, "bot", "GET", path, "", nil, userSubjectHeader, "sub-boss")
		do(401, "nobody", "GET", path, "", nil)
	}

	// Only people in the team change it, by their own sign-in.
	for _, caller := range []string{"boss", "ops", "root", "bot", "kazw", "scoped"} {
		do(403, caller, "POST", visibility, body("live", "signed_in"), nil)
		do(403, caller, "POST", visibility, kindBody("live", "team", test.String()), nil)
		do(403, caller, "POST", visibility, body("live", "signed_in"), nil, userSubjectHeader, "sub-adm")
	}
	do(401, "nobody", "POST", visibility, body("live", "signed_in"), nil)
	do(403, "adm", "POST", visibility, body("live", "signed_in"), nil, "Sec-Fetch-Site", "same-site")
	do(403, "adm", "POST", visibility, body("live", "signed_in"), nil, "Origin", "https://app.example.com")
	for _, bad := range []string{"nope", body("live", ""), body("live", "everyone"), body("Live", "team"), kindBody("live", "signed_in", "WEB_BUNDLE_CHANNEL_KIND_TSET")} {
		var e combinev1.WebBundleError
		if do(400, "adm", "POST", visibility, bad, &e); e.GetCode() != "invalid_request" {
			t.Errorf("%s: %v", bad, &e)
		}
	}
	opens("refused changes", nil)

	var set combinev1.SetWebBundleVisibilityResponse
	do(200, "adm", "POST", visibility, body("live", "signed_in"), &set, "Sec-Fetch-Site", "same-origin")
	if v := set.GetVisibility(); v.GetVisibility() != "signed_in" || !v.GetCanChange() || v.GetUpdatedBy().GetSubject() != "sub-adm" || v.GetUpdatedBy().GetUsername() != "adm" || v.GetUpdatedAt() == nil {
		t.Errorf("after the change = %v", v)
	}
	// Someone on the replaced build stays in; the other channel stays closed.
	opens("live is open", map[string]bool{"older": true, "newer": true})
	do(200, "adm", "GET", visibility+live, "", &got)
	if !proto.Equal(got.GetVisibility(), set.GetVisibility()) {
		t.Errorf("read %v, want %v", got.GetVisibility(), set.GetVisibility())
	}

	// Others see the channel and what is live, but not who changed it.
	for _, headers := range [][]string{nil, {userSubjectHeader, "sub-boss"}} {
		caller := "boss"
		if headers != nil {
			caller = "bot"
		}
		do(200, caller, "GET", visibility+live, "", &got, headers...)
		if v := got.GetVisibility(); v.GetVisibility() != "signed_in" || v.GetCanChange() || v.GetUpdatedBy() != nil || v.GetUpdatedAt() != nil {
			t.Errorf("%s reads %v", caller, v)
		}
		var p combinev1.WebBundlePromotion
		if do(200, caller, "GET", "/bundles/promotions"+live, "", &p, headers...); p.GetDigest() != newer {
			t.Errorf("%s: live = %v", caller, &p)
		}
	}
	do(200, "bot", "GET", visibility+live, "", &got, userSubjectHeader, "sub-adm")
	if got.GetVisibility().GetCanChange() || got.GetVisibility().GetUpdatedBy() == nil {
		t.Errorf("a service reads for a member: %v", got.GetVisibility())
	}
	do(403, "boss", "GET", visibility+beta, "", nil)
	do(403, "boss", "GET", "/bundles/promotions"+beta, "", nil)
	do(403, "boss", "POST", visibility, body("live", "team"), nil)

	// Only a release channel can be open, whichever of the two changes.
	for _, bad := range []string{body("beta", "signed_in"), kindBody("live", "signed_in", test.String())} {
		var e combinev1.WebBundleError
		if do(409, "adm", "POST", visibility, bad, &e); e.GetCode() != "test_channel" {
			t.Errorf("%s: %v", bad, &e)
		}
	}
	opens("refused kinds", map[string]bool{"older": true, "newer": true})
	kinds(live, release)
	kinds(beta, test)
	if do(200, "adm", "POST", visibility, kindBody("beta", "signed_in", release.String()), &set); set.GetVisibility().GetKind() != release {
		t.Errorf("after the change of kind = %v", set.GetVisibility())
	}
	kinds(beta, release)
	opens("both are open", map[string]bool{"older": true, "newer": true, "tested": true})
	do(200, "adm", "POST", visibility, body("live", "team"), nil)
	opens("live is closed again", map[string]bool{"tested": true})
	do(403, "boss", "GET", "/bundles/promotions"+live, "", nil)
	do(200, "adm", "POST", visibility, kindBody("live", "team", test.String()), nil)
	kinds(live, test)
}
