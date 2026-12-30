package web

import (
	"bytes"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

func TestBundleReadAPI(t *testing.T) {
	st := openTestStore(t)
	syncTeams := func(members ...string) {
		t.Helper()
		team := domain.Team{ID: "t1", Slug: "red", Projects: []domain.TeamProject{{ID: "prj_1", Name: "One"}}}
		for _, m := range members {
			team.Members = append(team.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: m}, Username: m})
		}
		other := domain.Team{ID: "t2", Slug: "blue", Projects: []domain.TeamProject{{ID: "prj_2", Name: "Two"}}, Members: []domain.TeamMember{
			{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-bob"}, Username: "bob"},
		}}
		if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{team, other}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	syncTeams("sub-alice")
	router := newPolicyRouter(t, st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true}, backend.BackendConfig{}, log.New(io.Discard))
	do := func(caller, method, path, body string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+caller)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Add(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	if w := do("root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:*", "principals": ["root"], "capabilities": ["bundle:upload", "bundle:promote"]},
		{"repo": "bundle:*", "principals": ["bot", "kazw", "adm"], "capabilities": ["bundle:read"]},
		{"repo": "*", "principals": ["bot", "ops", "adm"], "capabilities": ["bundle:act-for-user"]}
	]}`); w.Code != 200 {
		t.Fatalf("policy = %d: %s", w.Code, w.Body)
	}

	page := strings.Repeat("0123456789", 500)
	upload := func(project, app string, contents ...string) (string, *combinev1.WebBundleManifest) {
		t.Helper()
		req := bundleRequest(project, "", "job-"+app, contents...)
		req.AppId = app
		req.Manifest.Files[1].Path = "dir/a%2e ü.wasm"
		req.Manifest.Files[1].MediaType = "application/wasm"
		var up combinev1.BeginWebBundleUploadResponse
		if w := do("root", "POST", "/bundles/uploads", mustWire(t, req)); w.Code != 200 || wire.Unmarshal(w.Body.Bytes(), &up) != nil {
			t.Fatalf("begin = %d: %s", w.Code, w.Body)
		}
		for _, c := range contents {
			if w := do("root", "PUT", "/bundles/uploads/"+up.GetUploadId()+"/files/"+bundleSum(c), c); w.Code != 200 {
				t.Fatalf("put = %d: %s", w.Code, w.Body)
			}
		}
		var done combinev1.CompleteWebBundleUploadResponse
		if w := do("root", "POST", "/bundles/uploads/"+up.GetUploadId()+"/complete", ""); w.Code != 200 || wire.Unmarshal(w.Body.Bytes(), &done) != nil {
			t.Fatalf("complete = %d: %s", w.Code, w.Body)
		}
		return done.GetReceipt().GetDigest(), req.GetManifest()
	}
	digest, manifest := upload("prj_1", "app_1", page, "wasm")
	foreign, _ := upload("prj_2", "app_1", page, "secret")

	const alice = "sub-alice"
	build := "/prj_1/app_1/" + digest
	file := "/bundles/files" + build
	get := func(method, path string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		return do("bot", method, path, "", append([]string{userSubjectHeader, alice}, headers...)...)
	}

	var got combinev1.WebBundleManifest
	w := get("GET", "/bundles/manifests"+build)
	if w.Code != 200 || wire.Unmarshal(w.Body.Bytes(), &got) != nil || !proto.Equal(&got, manifest) {
		t.Errorf("manifest = %d: %s", w.Code, w.Body)
	}

	// Files come as stored, never compressed, whatever the client accepts.
	etag := `"` + bundleSum(page) + `"`
	for _, method := range []string{"GET", "HEAD"} {
		w := get(method, file+"/f0", "Accept-Encoding", "gzip")
		body := page
		if method == "HEAD" {
			body = ""
		}
		h := w.Header()
		if w.Code != 200 || w.Body.String() != body || h.Get("Content-Length") != "5000" || h.Get("Content-Type") != "text/html" ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("ETag") != etag || h.Get("Accept-Ranges") != "bytes" || h.Get("Content-Encoding") != "" {
			t.Errorf("%s = %d, %v, %d bytes", method, w.Code, h, w.Body.Len())
		}
	}
	w = get("GET", file+"/f0", "Range", "bytes=8-11", "Accept-Encoding", "gzip")
	if w.Code != 206 || w.Body.String() != "8901" || w.Header().Get("Content-Range") != "bytes 8-11/5000" {
		t.Errorf("range = %d, %q, %v", w.Code, w.Body, w.Header())
	}
	if w := get("GET", file+"/f0", "Range", "bytes=0-3", "If-Range", `"old"`); w.Code != 200 {
		t.Errorf("range of another version = %d", w.Code)
	}
	if w := get("GET", file+"/f0", "Range", "bytes=5000-"); w.Code != 416 {
		t.Errorf("range past the end = %d", w.Code)
	}
	if w := get("GET", file+"/f0", "If-None-Match", etag); w.Code != 304 || w.Body.Len() != 0 {
		t.Errorf("same ETag = %d", w.Code)
	}
	if w := get("GET", file+"/dir/a%252e%20%C3%BC.wasm"); w.Code != 200 || w.Body.String() != "wasm" || w.Header().Get("Content-Type") != "application/wasm" {
		t.Errorf("escaped path = %d: %s", w.Code, w.Body)
	}

	// Everything unknown or out of reach looks the same.
	unknown := do("bot", "GET", file+"/f0", "", userSubjectHeader, "sub-bob").Body.String()
	if !strings.Contains(unknown, "not_found") {
		t.Errorf("no access = %s", unknown)
	}
	for _, path := range []string{
		file + "/f1", file + "/", file + "/f0/", file + "/dir", file + "//f0", file + "/./f0", file + "/dir/../f0", file + "/dir/%2e%2e/f0", file + "/dir%2F..%2Ff0",
		file + "/../../../../prj_2/app_1/" + foreign + "/f0", file + "/../../../../../uploads", file + "/%2Fetc%2Fpasswd", file + "/..%5Cf0",
		"/bundles/files/prj_1/app_1/" + bundleSum("x") + "/f0", "/bundles/files/prj_1/app_2/" + digest + "/f0",
		"/bundles/files/prj_1/app_1/" + foreign + "/f0", "/bundles/files/prj_2/app_1/" + foreign + "/f0", "/bundles/files/prj_9/app_1/" + digest + "/f0",
		"/bundles/manifests/prj_1/app_1/" + bundleSum("x"), "/bundles/manifests/prj_1/app_1/" + foreign, "/bundles/manifests/prj_2/app_1/" + foreign,
	} {
		if w := get("GET", path); w.Code != 404 || w.Body.String() != unknown {
			t.Errorf("%s = %d: %s", path, w.Code, w.Body)
		}
	}

	for name, c := range map[string]struct {
		caller  string
		headers []string
		want    int
	}{
		"nobody":                 {"nobody", []string{userSubjectHeader, alice}, 401},
		"only acts for users":    {"ops", []string{userSubjectHeader, alice}, 403},
		"only reads":             {"kazw", []string{userSubjectHeader, alice}, 403},
		"a person":               {"adm", []string{userSubjectHeader, alice}, 403},
		"no user":                {"bot", nil, 400},
		"empty user":             {"bot", []string{userSubjectHeader, ""}, 400},
		"two users":              {"bot", []string{userSubjectHeader, alice, userSubjectHeader, "sub-bob"}, 400},
		"another team's user":    {"bot", []string{userSubjectHeader, "sub-bob"}, 404},
		"a username, no subject": {"bot", []string{userSubjectHeader, "alice"}, 404},
	} {
		for _, path := range []string{file + "/f0", "/bundles/manifests" + build} {
			if w := do(c.caller, "GET", path, "", c.headers...); w.Code != c.want {
				t.Errorf("%s: %s = %d, want %d: %s", name, path, w.Code, c.want, w.Body)
			}
		}
	}

	// Checked every time: a removed member is out after the next team sync, which
	// the policy provider notices within a second.
	syncTeams("sub-carol")
	for end := time.Now().Add(5 * time.Second); get("GET", file+"/f0").Code == 200 && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	for _, path := range []string{file + "/f0", "/bundles/manifests" + build} {
		if w := get("GET", path, "If-None-Match", etag); w.Code != 404 {
			t.Errorf("removed member: %s = %d", path, w.Code)
		}
	}

	// Pylon finds the live build for a user through the promotion read route,
	// with the same rights and header as the file routes.
	syncTeams("sub-alice")
	for end := time.Now().Add(5 * time.Second); get("GET", file+"/f0").Code != 200 && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	prior := int64(0)
	target := &combinev1.WebBundleReleaseTarget{
		ProjectId: "prj_1", AppId: "app_1", Channel: "live", ExpectedPriorRevision: &prior,
		SourceSha: bundleRequest("prj_1", "", "job-app_1", page, "wasm").GetSourceSha(), Digest: digest,
	}
	if w := do("root", "POST", "/bundles/promotions", mustWire(t, &combinev1.PromoteWebBundleRequest{Target: target})); w.Code != 200 {
		t.Fatalf("promote = %d: %s", w.Code, w.Body)
	}
	const live = "/bundles/promotions/prj_1/app_1/live"
	var promoted combinev1.WebBundlePromotion
	if w := do("bot", "GET", live, "", userSubjectHeader, alice); w.Code != 200 || wire.Unmarshal(w.Body.Bytes(), &promoted) != nil || promoted.GetDigest() != digest {
		t.Fatalf("live for alice = %d: %s", w.Code, w.Body)
	}
	// A user who may not open the app gets the same 404 as an unknown project.
	hidden := do("bot", "GET", live, "", userSubjectHeader, "sub-bob")
	unknownProject := do("bot", "GET", "/bundles/promotions/prj_9/app_1/live", "", userSubjectHeader, alice)
	if hidden.Code != 404 || unknownProject.Code != 404 || hidden.Body.String() != unknownProject.Body.String() {
		t.Errorf("hidden = %d %s, unknown project = %d %s", hidden.Code, hidden.Body, unknownProject.Code, unknownProject.Body)
	}
	for name, c := range map[string]struct {
		caller  string
		headers []string
		want    int
	}{
		"only reads":          {"kazw", []string{userSubjectHeader, alice}, 403},
		"only acts for users": {"ops", []string{userSubjectHeader, alice}, 403},
		"no user":             {"bot", nil, 403},
		"two users":           {"bot", []string{userSubjectHeader, alice, userSubjectHeader, alice}, 400},
	} {
		if w := do(c.caller, "GET", live, "", c.headers...); w.Code != c.want {
			t.Errorf("%s = %d, want %d: %s", name, w.Code, c.want, w.Body)
		}
	}
}

func TestBundleUploadAPI_AppID(t *testing.T) {
	call := newPolicyAPI(t, []string{"root"})
	req := bundleRequest("prj_1", "app_2", "job", "page")
	req.AppId = "app_1"
	// Refused before authorization, so also for those without permission.
	for _, user := range []string{"root", "kazw"} {
		if code, body := call(user, "POST", "/bundles/uploads", mustWire(t, req)); code != 400 || !strings.Contains(body, "invalid_request") {
			t.Errorf("%s: two different IDs = %d: %s", user, code, body)
		}
	}
}

// Either field names the app on every step of an upload.
func TestBundleUploadAPI_AppIDFields(t *testing.T) {
	var logged bytes.Buffer
	call := newPolicyAPIOn(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}}, log.NewWithOptions(&logged, log.Options{Formatter: log.JSONFormatter}))
	expect := func(want int, method, path, body string, into proto.Message) {
		t.Helper()
		code, resp := call("bot", method, path, body)
		wantNoGameID(t, resp)
		if code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, code, want, resp)
		}
		if into != nil {
			if err := wire.Unmarshal([]byte(resp), into); err != nil {
				t.Fatalf("%s: %v", resp, err)
			}
		}
	}
	// The policy target is the resolved app.
	if code, resp := call("root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:prj_1/app_1", "principals": ["bot"], "capabilities": ["bundle:upload"]}
	]}`); code != 200 {
		t.Fatalf("policy = %d: %s", code, resp)
	}
	request := func(job, app, old string) string {
		req := bundleRequest("prj_1", old, job, "page")
		req.AppId = app
		return mustWire(t, req)
	}
	for job, c := range map[string]struct{ app, old string }{
		"app_id": {"app_1", ""}, "game_id": {"", "app_1"}, "both": {"app_1", "app_1"},
	} {
		t.Run(job, func(t *testing.T) {
			logged.Reset()
			var up combinev1.BeginWebBundleUploadResponse
			expect(200, "POST", "/bundles/uploads", request(job, c.app, c.old), &up)
			path := "/bundles/uploads/" + up.GetUploadId()
			expect(200, "PUT", path+"/files/"+bundleSum("page"), "page", nil)
			var done combinev1.CompleteWebBundleUploadResponse
			expect(200, "POST", path+"/complete", "", &done)
			if r := done.GetReceipt(); r.GetAppId() != "app_1" || r.GetGameId() != "" {
				t.Errorf("receipt = %v", r)
			}
			if n := strings.Count(logged.String(), `"app":"app_1"`); n != 2 {
				t.Errorf("%d log lines name the app, want 2: %s", n, &logged)
			}
			// It is stored under the resolved app, whichever field names it.
			for _, retry := range []string{request(job, "app_1", ""), request(job, "", "app_1")} {
				var again combinev1.BeginWebBundleUploadResponse
				expect(200, "POST", "/bundles/uploads", retry, &again)
				if !proto.Equal(again.GetReceipt(), done.GetReceipt()) {
					t.Errorf("retry = %v, want the receipt %v", &again, done.GetReceipt())
				}
			}
		})
	}
	var refused combinev1.WebBundleError
	expect(400, "POST", "/bundles/uploads", request("differ", "app_1", "app_2"), &refused)
	if refused.GetCode() != "invalid_request" {
		t.Errorf("two different IDs = %v", &refused)
	}
	expect(403, "POST", "/bundles/uploads", request("other", "app_2", ""), nil)
}

func TestUIHealthNamesContracts(t *testing.T) {
	r := mux.NewRouter()
	registerUIRoutes(r, fstest.MapFS{}, "v1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ui/health", nil))
	var m commonv1.ServiceManifest
	if err := wire.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"workfort.combine.v1.web-bundle":       "/api/v1/bundles",
		"workfort.policy.v1":                   "/api/v1/policy/shared",
		"workfort.common.v1.delegation":        "/api/v1/provisioning",
		"workfort.common.v1.delegation_opt_in": "/api/v1/policy/setup-grants",
	}
	if !maps.Equal(m.GetCapabilityBasePaths(), want) || !slices.Equal(slices.Sorted(slices.Values(m.GetCapabilities())), slices.Sorted(maps.Keys(want))) {
		t.Errorf("manifest = %v", &m)
	}
}
