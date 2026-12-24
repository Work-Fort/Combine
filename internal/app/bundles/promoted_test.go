package bundles

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
)

// viewer is in the team of some projects. Every project in names has a team.
type viewer struct {
	own   map[string]bool
	names map[string]ProjectNames
}

func (v viewer) MaySee(c domain.WebBundleChannel, visibility string) bool {
	return v.own[c.ProjectID] || visibility == domain.VisibilitySignedIn && v.names[c.ProjectID].TeamID != ""
}

func (v viewer) Names(projectID string) ProjectNames { return v.names[projectID] }

// release stores a build with a title and makes it live, without its files.
func (e *env) release(project, app, channel, title string, revision int64) {
	e.Helper()
	e.releaseIn(e.store, project, app, channel, title, revision)
}

func (e *env) releaseIn(st domain.WebBundleStore, project, app, channel, title string, revision int64) {
	e.Helper()
	m := bundle("page")
	m.Launch.Title = title
	manifest, err := wire.Marshal(m)
	if err != nil {
		e.Fatal(err)
	}
	digest := Digest(m)
	if err := st.CreateWebBundle(e.Context(), &domain.WebBundle{ProjectID: project, Digest: digest, Manifest: string(manifest), CreatedAt: time.Now()}, nil); err != nil {
		e.Fatal(err)
	}
	if err := st.CreateWebBundlePromotion(e.Context(), &domain.WebBundlePromotion{
		WebBundleChannel: domain.WebBundleChannel{ProjectID: project, AppID: app, Channel: channel},
		Revision:         revision, SourceSHA: commitA, Digest: digest, PromotedBy: "flow", PromotedAt: time.Unix(1000+revision, 0),
	}); err != nil {
		e.Fatal(err)
	}
}

func (e *env) show(project, app, channel, visibility string, revision int64) {
	e.Helper()
	if err := e.store.CreateWebBundleVisibility(e.Context(), &domain.WebBundleVisibility{
		WebBundleChannel: domain.WebBundleChannel{ProjectID: project, AppID: app, Channel: channel},
		Revision:         revision, Visibility: visibility, ChangedAt: time.Now(),
	}); err != nil {
		e.Fatal(err)
	}
}

// promoted reads every page of a list.
func (e *env) promoted(req *combinev1.ListPromotedWebBundlesRequest, v Viewer) (found []*combinev1.PromotedWebBundle, pages int) {
	e.Helper()
	req = proto.CloneOf(req)
	for pages < 2000 {
		l, err := CheckPromotedList(req)
		if err != nil {
			e.Fatal(err)
		}
		resp, err := e.svc.Promoted(e.Context(), l, v)
		if err != nil {
			e.Fatal(err)
		}
		pages++
		found = append(found, resp.GetBundles()...)
		if req.PageToken = resp.GetNextPageToken(); req.PageToken == "" {
			return found, pages
		}
		if len(resp.GetBundles()) != l.size {
			e.Fatalf("a page of %d before the last one, want %d", len(resp.GetBundles()), l.size)
		}
	}
	e.Fatal("the list does not end")
	return nil, 0
}

func places(found []*combinev1.PromotedWebBundle) string {
	var out []string
	for _, b := range found {
		p := b.GetPromotion()
		out = append(out, p.GetProjectId()+"/"+p.GetAppId()+"/"+p.GetChannel())
	}
	return strings.Join(out, " ")
}

func TestPromotedFilters(t *testing.T) {
	onStores(t, func(e *env) {
		v := viewer{own: map[string]bool{"prj_1": true, "prj_4": true}, names: map[string]ProjectNames{
			"prj_1": {"One", "t_red", "Red Größe"}, "prj_2": {"Two", "t_blue", "Blue"}, "prj_3": {"Three", "t_blue", "Blue"},
		}}
		e.release("prj_1", "app_1", "live", "Old title", 1)
		e.release("prj_1", "app_1", "live", "beta", 2)
		e.release("prj_1", "app_1", "test", "Zulu", 1)
		e.release("prj_1", "app_2", "live", "Alpha", 1)
		e.release("prj_2", "app_1", "live", "alpha", 1)
		e.release("prj_2", "app_1", "test", "Hidden", 1)
		e.release("prj_2", "app_2", "live", "100% \"Blue\" \u00c9t\u00e9", 1)
		e.release("prj_3", "app_1", "live", "Closed again", 1)
		e.release("prj_4", "app_1", "live", "No team", 1)
		e.release("prj_5", "app_1", "live", "Opened, but the team is gone", 1)
		e.show("prj_2", "app_1", "live", "signed_in", 1)
		e.show("prj_2", "app_2", "live", "signed_in", 1)
		e.show("prj_3", "app_1", "live", "signed_in", 1)
		e.show("prj_3", "app_1", "live", "team", 2)
		e.show("prj_5", "app_1", "live", "signed_in", 1)

		type request = combinev1.ListPromotedWebBundlesRequest
		const everything = "prj_2/app_2/live prj_1/app_2/live prj_2/app_1/live prj_1/app_1/live prj_4/app_1/live prj_1/app_1/test"
		for name, c := range map[string]struct {
			req  *request
			want string
		}{
			"all":                       {&request{AllProjects: true}, everything},
			"no projects":               {&request{}, ""},
			"no projects, but a team":   {&request{TeamIds: []string{"t_red"}}, ""},
			"no projects, but a search": {&request{TitleQuery: "alpha", Channel: "live"}, ""},
			"projects":                  {&request{ProjectIds: []string{"prj_1", "prj_3", "prj_9", "*", ""}}, "prj_1/app_2/live prj_1/app_1/live prj_1/app_1/test"},
			"only hidden projects":      {&request{ProjectIds: []string{"prj_3"}}, ""},
			"channel":                   {&request{AllProjects: true, Channel: "test"}, "prj_1/app_1/test"},
			"unknown channel":           {&request{AllProjects: true, Channel: "x"}, ""},
			"title":                     {&request{AllProjects: true, TitleQuery: "ALPH"}, "prj_1/app_2/live prj_2/app_1/live"},
			"title of an older build":   {&request{AllProjects: true, TitleQuery: "old title"}, ""},
			"hidden title":              {&request{AllProjects: true, TitleQuery: "hidden"}, ""},
			"wildcards are text":        {&request{AllProjects: true, TitleQuery: "0% \""}, "prj_2/app_2/live"},
			"other Unicode form":        {&request{AllProjects: true, TitleQuery: "E\u0301TE\u0301"}, "prj_2/app_2/live"},
			"title or team":             {&request{AllProjects: true, TitleQuery: "blue"}, "prj_2/app_2/live prj_2/app_1/live"},
			"team name":                 {&request{AllProjects: true, TitleQuery: "GRÖSSE"}, "prj_1/app_2/live prj_1/app_1/live prj_1/app_1/test"},
			"team":                      {&request{AllProjects: true, TeamIds: []string{"t_red"}}, "prj_1/app_2/live prj_1/app_1/live prj_1/app_1/test"},
			"teams":                     {&request{AllProjects: true, Channel: "live", TeamIds: []string{"t_red", "t_blue", "t_x"}}, "prj_2/app_2/live prj_1/app_2/live prj_2/app_1/live prj_1/app_1/live"},
			"unknown team":              {&request{AllProjects: true, TeamIds: []string{"t_x"}}, ""},
			"empty team ID":             {&request{AllProjects: true, TeamIds: []string{""}}, ""},
			"team and project":          {&request{ProjectIds: []string{"prj_1"}, TeamIds: []string{"t_blue"}}, ""},
			"everything at once":        {&request{ProjectIds: []string{"prj_1", "prj_2"}, TeamIds: []string{"t_blue"}, Channel: "live", TitleQuery: "alpha"}, "prj_2/app_1/live"},
		} {
			for _, size := range []int32{0, 1, 2} {
				c.req.PageSize = size
				if found, _ := e.promoted(c.req, v); places(found) != c.want {
					e.Errorf("%s, page size %d = %q, want %q", name, size, places(found), c.want)
				}
			}
		}
		if found, _ := e.promoted(&request{AllProjects: true}, viewer{}); len(found) != 0 {
			e.Errorf("a stranger sees %v", found)
		}

		found, _ := e.promoted(&request{AllProjects: true, TitleQuery: "beta"}, v)
		want := &combinev1.PromotedWebBundle{
			Promotion: &combinev1.WebBundlePromotion{
				ProjectId: "prj_1", AppId: "app_1", GameId: "app_1", Channel: "live", Revision: 2, SourceSha: commitA,
				Kind: combinev1.WebBundleChannelKind_WEB_BUNDLE_CHANNEL_KIND_RELEASE,
			},
			Launch: bundle("page").GetLaunch(), Visibility: "team", ProjectName: "One", TeamId: "t_red", TeamDisplayName: "Red Größe",
		}
		want.Launch.Title = "beta"
		if len(found) != 1 {
			e.Fatalf("entries = %v", found)
		}
		if at := found[0].GetPromotion().GetPromotedAt().AsTime(); at.Unix() != 1002 {
			e.Errorf("promoted at %s", at)
		}
		want.Promotion.Digest, want.Promotion.PromotedAt = found[0].GetPromotion().GetDigest(), found[0].GetPromotion().GetPromotedAt()
		if !proto.Equal(found[0], want) || !sha256Pattern.MatchString(want.GetPromotion().GetDigest()) {
			e.Errorf("entry = %v, want %v", found[0], want)
		}
		if found, _ = e.promoted(&request{ProjectIds: []string{"prj_2"}}, v); found[0].GetVisibility() != "signed_in" {
			e.Errorf("visibility = %q", found[0].GetVisibility())
		}
	})
}

func TestPromotedManyEntries(t *testing.T) {
	const projects, apps = 300, 4
	onStores(t, func(e *env) {
		v := viewer{own: map[string]bool{}, names: map[string]ProjectNames{}}
		var want []string
		// One transaction, because a commit for each entry takes a minute.
		if err := e.store.Transaction(e.Context(), func(tx domain.Store) error {
			for i := range projects {
				project := fmt.Sprintf("prj_%d", i)
				v.names[project] = ProjectNames{"P", fmt.Sprintf("t_%d", i%10), fmt.Sprintf("Team %d", i%10)}
				v.own[project] = i%3 != 0
				for j := range apps {
					// Many share a title.
					title, app := fmt.Sprintf("Title %d", i%7), fmt.Sprintf("app_%d", j)
					e.releaseIn(tx, project, app, "live", title, 1)
					if v.own[project] {
						want = append(want, title+" "+project+"/"+app+"/live")
					}
				}
			}
			return nil
		}); err != nil {
			e.Fatal(err)
		}
		slices.SortFunc(want, func(a, b string) int {
			return slices.Compare(strings.FieldsFunc(a, func(r rune) bool { return r == '/' }), strings.FieldsFunc(b, func(r rune) bool { return r == '/' }))
		})
		all := &combinev1.ListPromotedWebBundlesRequest{AllProjects: true}
		for size, pages := range map[int32]int{0: 16, 37: 22, 500: 2, 1 << 30: 2} {
			all.PageSize = size
			start := time.Now()
			found, n := e.promoted(all, v)
			e.Logf("page size %d: %s per page", size, time.Since(start)/time.Duration(n))
			var got []string
			for _, b := range found {
				got = append(got, b.GetLaunch().GetTitle()+" "+places([]*combinev1.PromotedWebBundle{b}))
			}
			if n != pages || !slices.Equal(got, want) {
				e.Errorf("page size %d: %d entries on %d pages, want %d on %d in order", size, len(got), n, len(want), pages)
			}
		}

		// Every project named, the visible ones of one team, on one page.
		req := &combinev1.ListPromotedWebBundlesRequest{TitleQuery: "team 4", PageSize: 500}
		for id := range v.names {
			req.ProjectIds = append(req.ProjectIds, id)
		}
		if found, _ := e.promoted(req, v); len(found) != 20*apps {
			e.Errorf("%d entries of one team, want %d", len(found), 20*apps)
		}
	})
}

// A page goes on after an entry that is gone, without skipping or repeating.
func TestPromotedChangesBetweenPages(t *testing.T) {
	onStores(t, func(e *env) {
		for _, title := range []string{"a", "b", "c"} {
			e.release("prj_1", "app_"+title, "live", title, 1)
			e.show("prj_1", "app_"+title, "live", "signed_in", 1)
		}
		v := viewer{names: map[string]ProjectNames{"prj_1": {"One", "t1", "T"}}}
		page := func(token string) *combinev1.ListPromotedWebBundlesResponse {
			e.Helper()
			l, err := CheckPromotedList(&combinev1.ListPromotedWebBundlesRequest{AllProjects: true, PageSize: 2, PageToken: token})
			if err != nil {
				e.Fatal(err)
			}
			resp, err := e.svc.Promoted(e.Context(), l, v)
			if err != nil {
				e.Fatal(err)
			}
			return resp
		}
		first := page("")
		e.show("prj_1", "app_b", "live", "team", 2)
		if next := page(first.GetNextPageToken()); places(next.GetBundles()) != "prj_1/app_c/live" || next.GetNextPageToken() != "" {
			e.Errorf("next page = %v", next)
		}
	})
}

func TestCheckPromotedList(t *testing.T) {
	type request = combinev1.ListPromotedWebBundlesRequest
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, c := range map[string]struct {
		req *request
		ok  bool
	}{
		"empty":             {&request{}, true},
		"all":               {&request{AllProjects: true, TeamIds: []string{"t"}, Channel: "live"}, true},
		"token":             {&request{PageToken: encode(`["any \" title","prj_1","app_1","live"]`)}, true},
		"all and projects":  {&request{AllProjects: true, ProjectIds: []string{"prj_1"}}, false},
		"all and empty ID":  {&request{AllProjects: true, ProjectIds: []string{""}}, false},
		"bad channel":       {&request{Channel: "Live"}, false},
		"negative size":     {&request{PageSize: -1}, false},
		"not base64":        {&request{PageToken: "!"}, false},
		"not JSON":          {&request{PageToken: encode("x")}, false},
		"short token":       {&request{PageToken: encode(`["t","prj_1","app_1"]`)}, false},
		"long token":        {&request{PageToken: encode(`["t","prj_1","app_1","live","x"]`)}, false},
		"bad app in token":  {&request{PageToken: encode(`["t","prj_1","../x","live"]`)}, false},
		"null in the token": {&request{PageToken: encode(`null`)}, false},
	} {
		l, err := CheckPromotedList(c.req)
		if !c.ok {
			if err == nil {
				t.Errorf("%s: accepted", name)
				continue
			}
			wantCode(t, err, CodeInvalidRequest)
		} else if err != nil || l.size != defaultPageSize {
			t.Errorf("%s = %+v, %v", name, l, err)
		}
	}
	if l, err := CheckPromotedList(&request{PageSize: 501}); err != nil || l.size != maxPageSize {
		t.Errorf("size = %d, %v", l.size, err)
	}
}
