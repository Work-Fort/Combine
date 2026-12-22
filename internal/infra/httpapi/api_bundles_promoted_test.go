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

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestBundlePromotedAPI(t *testing.T) {
	st := openTestStore(t)
	member := func(kind, id string) domain.TeamMember {
		return domain.TeamMember{Principal: domain.Principal{Kind: kind, ID: id}, Username: "name-of-" + id}
	}
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{
		{
			ID: "t1", Slug: "red", DisplayName: "Red Team", Projects: []domain.TeamProject{{ID: "prj_1", Name: "One"}},
			Members: []domain.TeamMember{member(domain.PrincipalUser, "sub-adm"), member(domain.PrincipalAgent, "robot")},
		},
		{
			ID: "t2", Slug: "blue", DisplayName: "Blue Team", Projects: []domain.TeamProject{{ID: "prj_2", Name: "Two"}},
			Members: []domain.TeamMember{member(domain.PrincipalUser, "sub-boss")},
		},
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i, c := range []domain.WebBundleChannel{
		{ProjectID: "prj_1", AppID: "app_1", Channel: "live"},
		{ProjectID: "prj_1", AppID: "app_2", Channel: "live"},
		{ProjectID: "prj_2", AppID: "app_1", Channel: "live"},
		{ProjectID: "prj_9", AppID: "app_1", Channel: "live"}, // in no team
	} {
		digest := bundleSum(fmt.Sprint(i))
		manifest := mustWire(t, &combinev1.WebBundleManifest{Launch: &combinev1.WebBundleLaunch{EntryPoint: "f0", Title: fmt.Sprintf("App %d", i)}})
		if err := st.CreateWebBundle(t.Context(), &domain.WebBundle{ProjectID: c.ProjectID, Digest: digest, Manifest: manifest}, nil); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateWebBundlePromotion(t.Context(), &domain.WebBundlePromotion{WebBundleChannel: c, Revision: 1, Digest: digest}); err != nil {
			t.Fatal(err)
		}
		if c.AppID == "app_2" || c.ProjectID == "prj_9" {
			if err := st.CreateWebBundleVisibility(t.Context(), &domain.WebBundleVisibility{WebBundleChannel: c, Revision: 1, Visibility: "signed_in"}); err != nil {
				t.Fatal(err)
			}
		}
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
		return w
	}
	if w := do("root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:*", "principals": ["ops"], "capabilities": ["bundle:promote", "bundle:read"]},
		{"repo": "bundle:prj_1/*", "principals": ["bot"], "capabilities": ["bundle:read"]},
		{"repo": "*", "principals": ["bot"], "capabilities": ["bundle:act-for-user"]}
	]}`); w.Code != 200 {
		t.Fatal(w.Body)
	}

	const all = `{"all_projects": true, "channel": "live"}`
	for name, c := range map[string]struct {
		caller, body string
		user         []string
		code         int
		want         string
	}{
		"member":                        {"adm", all, nil, 200, "prj_1/app_1 prj_1/app_2"},
		"member of another team":        {"boss", all, nil, 200, "prj_1/app_2 prj_2/app_1"},
		"for a user, with bundle:read":  {"bot", all, []string{"sub-adm"}, 200, "prj_1/app_1 prj_1/app_2"},
		"for a user, partly readable":   {"bot", all, []string{"sub-boss"}, 200, "prj_1/app_2"},
		"for someone in no team":        {"bot", all, []string{"sub-x"}, 200, "prj_1/app_2"},
		"empty project set":             {"adm", `{}`, nil, 200, ""},
		"projects":                      {"adm", `{"project_ids": ["prj_1", "prj_2"], "title_query": "app 0"}`, nil, 200, "prj_1/app_1"},
		"team":                          {"boss", `{"all_projects": true, "team_ids": ["t1"]}`, nil, 200, "prj_1/app_2"},
		"team name":                     {"boss", `{"all_projects": true, "title_query": "blue"}`, nil, 200, "prj_2/app_1"},
		"all with projects":             {"adm", `{"all_projects": true, "project_ids": ["prj_1"]}`, nil, 400, ""},
		"not JSON":                      {"adm", `x`, nil, 400, ""},
		"bad token":                     {"adm", `{"page_token": "x"}`, nil, 400, ""},
		"two users":                     {"bot", all, []string{"sub-adm", "sub-boss"}, 400, ""},
		"service for nobody":            {"bot", all, nil, 403, ""},
		"rights but no person":          {"ops", all, nil, 403, ""},
		"naming a user without a right": {"ops", all, []string{"sub-adm"}, 403, ""},
		"person naming another":         {"boss", all, []string{"sub-adm"}, 403, ""},
		"agent of the team":             {"robot", all, nil, 403, ""},
		"not signed in":                 {"nobody", all, nil, 401, ""},
	} {
		w := do(c.caller, "POST", "/bundles/promoted", c.body, c.user...)
		if w.Code != c.code {
			t.Errorf("%s = %d, want %d: %s", name, w.Code, c.code, w.Body)
			continue
		}
		if c.code != 200 {
			continue
		}
		var resp combinev1.ListPromotedWebBundlesResponse
		if err := wire.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, b := range resp.GetBundles() {
			p := b.GetPromotion()
			got = append(got, p.GetProjectId()+"/"+p.GetAppId())
			names := map[string]string{"prj_1": "One t1 Red Team", "prj_2": "Two t2 Blue Team"}[p.GetProjectId()]
			if b.GetProjectName()+" "+b.GetTeamId()+" "+b.GetTeamDisplayName() != names {
				t.Errorf("%s: names = %v", name, b)
			}
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s = %q, want %q", name, got, c.want)
		}
		if s := w.Body.String(); strings.Contains(s, "sub-") || strings.Contains(s, "robot") {
			t.Errorf("%s names members: %s", name, s)
		}
	}
}
