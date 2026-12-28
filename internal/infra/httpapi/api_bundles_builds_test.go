package web

import (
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

func TestBundleBuildsAPI(t *testing.T) {
	st := openTestStore(t)
	member := func(kind, id string) domain.TeamMember {
		return domain.TeamMember{Principal: domain.Principal{Kind: kind, ID: id}, Username: id}
	}
	// adm and robot are in the team that owns prj_1, boss in another.
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{
		{
			ID: "t1", Slug: "red", Projects: []domain.TeamProject{{ID: "prj_1", Name: "One"}},
			Members: []domain.TeamMember{member(domain.PrincipalUser, "sub-adm"), member(domain.PrincipalAgent, "robot")},
		},
		{
			ID: "t2", Slug: "blue", Projects: []domain.TeamProject{{ID: "prj_2", Name: "Two"}},
			Members: []domain.TeamMember{member(domain.PrincipalUser, "sub-boss")},
		},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	router := newPolicyRouter(t, st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true}, backend.BackendConfig{}, log.New(io.Discard))
	do := func(caller, method, path, body string, onBehalfOf ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+caller)
		for _, user := range onBehalfOf {
			req.Header.Add(userSubjectHeader, user)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		wantNoGameID(t, w.Body.String())
		return w
	}
	must := func(into proto.Message, caller, method, path, body string) {
		t.Helper()
		w := do(caller, method, path, body)
		if w.Code != 200 {
			t.Fatalf("%s %s = %d: %s", method, path, w.Code, w.Body)
		}
		if into != nil {
			if err := wire.Unmarshal(w.Body.Bytes(), into); err != nil {
				t.Fatal(err)
			}
		}
	}
	must(nil, "root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:*", "principals": ["root"], "capabilities": ["bundle:upload", "bundle:promote"]},
		{"repo": "bundle:prj_1/app_1", "principals": ["ops"], "capabilities": ["bundle:promote"]},
		{"repo": "bundle:prj_1/app_1", "principals": ["bot", "kazw"], "capabilities": ["bundle:read"]},
		{"repo": "*", "principals": ["bot"], "capabilities": ["bundle:act-for-user"]}
	]}`)
	upload := func(job, content string) *combinev1.WebBundleReceipt {
		t.Helper()
		var up combinev1.BeginWebBundleUploadResponse
		must(&up, "root", "POST", "/bundles/uploads", mustWire(t, bundleRequest("prj_1", "app_1", job, content)))
		path := "/bundles/uploads/" + up.GetUploadId()
		must(nil, "root", "PUT", path+"/files/"+bundleSum(content), content)
		var done combinev1.CompleteWebBundleUploadResponse
		must(&done, "root", "POST", path+"/complete", "")
		return done.GetReceipt()
	}
	const builds = "/bundles/builds/prj_1/app_1"
	receipts := map[string]*combinev1.WebBundleReceipt{"job1": upload("job1", "one"), "job2": upload("job2", "two")}
	prior := int64(0)
	must(nil, "ops", "POST", "/bundles/promotions", mustWire(t, &combinev1.PromoteWebBundleRequest{Target: &combinev1.WebBundleReleaseTarget{
		ProjectId: "prj_1", AppId: "app_1", Channel: "live", ExpectedPriorRevision: &prior,
		SourceSha: receipts["job1"].GetSourceSha(), Digest: receipts["job1"].GetDigest(),
	}}))

	for name, c := range map[string]struct {
		caller, path string
		user         []string
		want         int
	}{
		"bundle:promote":                   {"ops", builds, nil, 200},
		"bundle:read":                      {"bot", builds, nil, 200},
		"same app in game_id":              {"bot", builds + "?game_id=app_1", nil, 200},
		"team member":                      {"adm", builds, nil, 200},
		"for a team member":                {"bot", builds, []string{"sub-adm"}, 200},
		"for someone else":                 {"bot", builds, []string{"sub-boss"}, 404},
		"for nobody known":                 {"bot", builds, []string{"sub-x"}, 404},
		"for a user without act-for-user":  {"kazw", builds, []string{"sub-adm"}, 403},
		"for a user without any right":     {"boss", builds, []string{"sub-adm"}, 404},
		"person outside the team":          {"boss", builds, nil, 404},
		"key without the scope":            {"scoped", builds, nil, 404},
		"agent of the team without rights": {"robot", builds, nil, 403},
		"agent, other project":             {"robot", "/bundles/builds/prj_2/app_1", nil, 404},
		"rights on another app only":       {"ops", "/bundles/builds/prj_1/app_2", nil, 404},
		"hidden project":                   {"adm", "/bundles/builds/prj_2/app_1", nil, 404},
		"unknown project":                  {"adm", "/bundles/builds/prj_9/app_1", nil, 404},
		"unknown app":                      {"adm", "/bundles/builds/prj_1/app_9", nil, 404},
		"unknown app, every right":         {"root", "/bundles/builds/prj_1/app_9", nil, 404},
		"not signed in":                    {"nobody", builds, nil, 401},
		"two users":                        {"bot", builds, []string{"sub-adm", "sub-boss"}, 400},
		"bad token":                        {"ops", builds + "?page_token=x", nil, 400},
		"bad size":                         {"ops", builds + "?page_size=x", nil, 400},
		"negative size":                    {"ops", builds + "?page_size=-1", nil, 400},
		"bad query":                        {"ops", builds + "?page_size=%zz", nil, 400},
		"two apps, before any check":       {"boss", builds + "?game_id=app_2", nil, 400},
	} {
		w := do(c.caller, "GET", c.path, "", c.user...)
		if w.Code != c.want {
			t.Errorf("%s = %d, want %d: %s", name, w.Code, c.want, w.Body)
			continue
		}
		var refused combinev1.WebBundleError
		switch body := strings.TrimSpace(w.Body.String()); w.Code {
		case 200:
			var got combinev1.ListWebBundleBuildsResponse
			if err := wire.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.GetBuilds()) != 2 || got.GetNextPageToken() != "" {
				t.Errorf("%s = %v, %v", name, &got, err)
			}
			for _, b := range got.GetBuilds() {
				job := b.GetReceipt().GetJobId()
				if !proto.Equal(b.GetReceipt(), receipts[job]) || strings.Join(b.GetLiveChannels(), ",") != map[string]string{"job1": "live"}[job] {
					t.Errorf("%s: build = %v", name, b)
				}
			}
		case 403:
			if body != `{"error":"forbidden"}` {
				t.Errorf("%s = %s", name, body)
			}
		case 404:
			// The same for every reason.
			if want := strings.TrimSpace(do("root", "GET", "/bundles/builds/prj_9/app_9", "").Body.String()); body != want || !strings.Contains(body, `"not_found"`) {
				t.Errorf("%s = %s, want %s", name, body, want)
			}
		case 400:
			if err := wire.Unmarshal(w.Body.Bytes(), &refused); err != nil || refused.GetCode() != "invalid_request" {
				t.Errorf("%s = %s", name, body)
			}
		}
	}

	var first, second combinev1.ListWebBundleBuildsResponse
	must(&first, "ops", "GET", builds+"?page_size=1", "")
	must(&second, "ops", "GET", builds+"?page_size=1&page_token="+first.GetNextPageToken(), "")
	if len(first.GetBuilds()) != 1 || len(second.GetBuilds()) != 1 || second.GetNextPageToken() != "" ||
		first.GetBuilds()[0].GetReceipt().GetJobId() == second.GetBuilds()[0].GetReceipt().GetJobId() {
		t.Errorf("pages = %v, %v", &first, &second)
	}
}

// Without a policy nobody holds a right, so nobody learns of a project.
func TestBundleBuildsAPI_LegacyMode(t *testing.T) {
	if code, body := newPolicyAPI(t, nil)("kazw", "GET", "/bundles/builds/prj_1/app_1", ""); code != 404 {
		t.Errorf("list = %d: %s", code, body)
	}
}
