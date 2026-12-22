package web

import (
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestBundleCoverAPI(t *testing.T) {
	st := openTestStore(t)
	user := func(name string) []domain.TeamMember {
		return []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-" + name}, Username: name}}
	}
	// bot is no person, whatever the directory says.
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{
		{ID: "t1", Slug: "red", Projects: []domain.TeamProject{{ID: "prj_1", Name: "One"}}, Members: append(user("adm"), user("bot")...)},
		{ID: "t2", Slug: "blue", Projects: []domain.TeamProject{{ID: "prj_2", Name: "Two"}}, Members: user("boss")},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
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
		{"repo": "bundle:*", "principals": ["root"], "capabilities": ["bundle:upload"]},
		{"repo": "bundle:*", "principals": ["bot"], "capabilities": ["bundle:read"]},
		{"repo": "*", "principals": ["bot"], "capabilities": ["bundle:act-for-user"]}
	]}`); w.Code != 200 {
		t.Fatalf("policy = %d: %s", w.Code, w.Body)
	}

	image := "\x89PNG\r\n\x1a\n" + strings.Repeat("cover", 1000)
	upload := func(project, app, cover string) string {
		t.Helper()
		req := bundleRequest(project, "", "job-"+app, "page", image)
		req.AppId = app
		req.Manifest.Files[1].MediaType = "image/png"
		req.Manifest.Launch.Cover = cover
		var up combinev1.BeginWebBundleUploadResponse
		if w := do("root", "POST", "/bundles/uploads", mustWire(t, req)); w.Code != 200 || wire.Unmarshal(w.Body.Bytes(), &up) != nil {
			t.Fatalf("begin = %d: %s", w.Code, w.Body)
		}
		for _, c := range []string{"page", image} {
			if w := do("root", "PUT", "/bundles/uploads/"+up.GetUploadId()+"/files/"+bundleSum(c), c); w.Code != 200 {
				t.Fatalf("put = %d: %s", w.Code, w.Body)
			}
		}
		var done combinev1.CompleteWebBundleUploadResponse
		if w := do("root", "POST", "/bundles/uploads/"+up.GetUploadId()+"/complete", ""); w.Code != 200 || wire.Unmarshal(w.Body.Bytes(), &done) != nil {
			t.Fatalf("complete = %d: %s", w.Code, w.Body)
		}
		return done.GetReceipt().GetDigest()
	}
	digest := upload("prj_1", "app_1", "f1")
	plain := upload("prj_1", "app_2", "")
	cover := "/bundles/covers/prj_1/app_1/" + digest

	// The image comes as stored, never compressed.
	etag := `"` + bundleSum(image) + `"`
	for method, body := range map[string]string{"GET": image, "HEAD": ""} {
		w := do("adm", method, cover, "", "Accept-Encoding", "gzip")
		h := w.Header()
		if w.Code != 200 || w.Body.String() != body || h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("ETag") != etag || h.Get("Content-Length") != strconv.Itoa(len(image)) || h.Get("Content-Encoding") != "" || h.Get("Cache-Control") != "private, no-cache" {
			t.Errorf("%s = %d, %v, %d bytes", method, w.Code, h, w.Body.Len())
		}
	}
	if w := do("adm", "GET", cover, "", "If-None-Match", etag); w.Code != 304 || w.Body.Len() != 0 {
		t.Errorf("same ETag = %d", w.Code)
	}

	if w := do("nobody", "GET", cover, ""); w.Code != 401 {
		t.Errorf("not signed in = %d", w.Code)
	}
	unknown := do("adm", "GET", "/bundles/covers/prj_1/app_1/"+bundleSum("x"), "").Body.String()
	if !strings.Contains(unknown, "not_found") {
		t.Errorf("unknown build = %s", unknown)
	}
	for name, c := range map[string]struct {
		caller, path string
		headers      []string
	}{
		"another team":           {"boss", cover, nil},
		"another team, cached":   {"boss", cover, []string{"If-None-Match", etag}},
		"a user in the header":   {"boss", cover, []string{userSubjectHeader, "sub-adm"}},
		"a service":              {"bot", cover, nil},
		"a service for a user":   {"bot", cover, []string{userSubjectHeader, "sub-adm"}},
		"no cover":               {"adm", "/bundles/covers/prj_1/app_2/" + plain, nil},
		"build of another app":   {"adm", "/bundles/covers/prj_1/app_1/" + plain, nil},
		"app without this build": {"adm", "/bundles/covers/prj_1/app_2/" + digest, nil},
		"another project":        {"boss", "/bundles/covers/prj_2/app_1/" + digest, nil},
		"dot segments":           {"adm", "/bundles/covers/prj_1/../prj_1/app_1/" + digest, nil},
	} {
		if w := do(c.caller, "GET", c.path, "", c.headers...); w.Code != 404 || w.Body.String() != unknown || w.Header().Get("ETag") != "" {
			t.Errorf("%s = %d: %s", name, w.Code, w.Body)
		}
	}
	// The other routes stay closed to people.
	if w := do("adm", "GET", "/bundles/files/prj_1/app_1/"+digest+"/f1", ""); w.Code != 403 {
		t.Errorf("file for a person = %d", w.Code)
	}
}
