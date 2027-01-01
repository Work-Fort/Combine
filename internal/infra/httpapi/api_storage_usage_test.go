package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/storageusage"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testports"
)

type usageAPI struct {
	*browseAPI
	store domain.Store
	usage *storageusage.Service
}

// newUsageAPI sets up the repositories org/app (1000 bytes and 24 in LFS) and
// secret/x (3000), and builds of app_1 ("mine" and "both") and, if shared is set, of
// app_2 ("both" and "other"). root, kazw and adm
// administer the policy and read everything, ops reads org/ and promotes app_1.
func newUsageAPI(t *testing.T, shared bool) *usageAPI {
	t.Helper()
	st := openTestStore(t)
	a := &usageAPI{browseAPI: &browseAPI{t: t, repoDir: t.TempDir()}, store: st}
	ctx, auth := newPolicyContext(t, config.DefaultConfig(), st, policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Ports: testports.Repos(a.repoDir)}, log.New(io.Discard))
	a.router, a.usage = NewRouter(ctx, auth), backend.FromContext(ctx).StorageUsage()
	a.expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "bundle:*", "principals": ["root"], "capabilities": ["bundle:upload", "bundle:promote"]},
		{"repo": "bundle:prj_1/app_1", "principals": ["ops"], "capabilities": ["bundle:promote"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:read"]},
		{"repo": "*", "principals": ["kazw", "adm"], "capabilities": ["policy:admin"]}
	]}`, "")
	for name, size := range map[string]int{"org/app": 1000, "secret/x": 3000} {
		if err := st.CreateRepo(t.Context(), &domain.Repo{Name: name}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(a.bare(name), "objects"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(a.bare(name), "objects", "x"), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateLFSObject(t.Context(), a.repo("org/app"), strings.Repeat("a", 64), 24); err != nil {
		t.Fatal(err)
	}
	a.upload("app_1", "job1", "mine", "both")
	if shared {
		a.upload("app_2", "job2", "both", "other")
	}
	return a
}

func (a *usageAPI) repo(name string) int64 {
	a.t.Helper()
	r, err := a.store.GetRepoByName(a.t.Context(), name)
	if err != nil {
		a.t.Fatal(err)
	}
	return r.ID
}

func (a *usageAPI) upload(app, job string, contents ...string) {
	a.t.Helper()
	var up combinev1.BeginWebBundleUploadResponse
	body := a.expect(200, "root", "POST", "/bundles/uploads", mustWire(a.t, bundleRequest("prj_1", app, job, contents...)), "")
	if err := wire.Unmarshal([]byte(body), &up); err != nil {
		a.t.Fatal(err)
	}
	path := "/bundles/uploads/" + up.GetUploadId()
	for _, c := range contents {
		if w := a.do("root", "PUT", path+"/files/"+bundleSum(c), c); w.Code != 200 && w.Code != 404 {
			a.t.Fatalf("upload = %d: %s", w.Code, w.Body)
		}
	}
	a.expect(200, "root", "POST", path+"/complete", "", "")
}

func (a *usageAPI) get(user, query string) *httptest.ResponseRecorder {
	a.t.Helper()
	req := httptest.NewRequestWithContext(a.t.Context(), "GET", "/v1/storage/usage"+query, nil)
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, req)
	if got := w.Header().Get("Cache-Control"); got != "private, no-store" {
		a.t.Errorf("%s %s: Cache-Control = %q", user, query, got)
	}
	return w
}

// body returns an answer without the time, which it checks.
func (a *usageAPI) body(user, query string) string {
	a.t.Helper()
	w := a.get(user, query)
	var u commonv1.StorageUsage
	if err := wire.Unmarshal(w.Body.Bytes(), &u); w.Code != 200 || err != nil || !u.GetAsOf().IsValid() {
		a.t.Fatalf("%s %s = %d, %v: %s", user, query, w.Code, err, w.Body)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
		a.t.Fatal(err)
	}
	delete(fields, "as_of")
	out, err := json.Marshal(fields)
	if err != nil {
		a.t.Fatal(err)
	}
	return string(out)
}

func (a *usageAPI) want(user, query, want string) {
	a.t.Helper()
	want = strings.NewReplacer("APP", strconv.FormatInt(a.repo("org/app"), 10), "SECRET", strconv.FormatInt(a.repo("secret/x"), 10)).Replace(want)
	var sorted any
	if err := json.Unmarshal([]byte(want), &sorted); err != nil {
		a.t.Fatal(err)
	}
	var got any
	if err := json.Unmarshal([]byte(a.body(user, query)), &got); err != nil {
		a.t.Fatal(err)
	}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(sorted)
	if !bytes.Equal(g, w) {
		a.t.Errorf("%s %s\n got %s\nwant %s", user, query, g, w)
	}
}

const (
	usageApp    = `{"kind": "repository", "id": "APP", "name": "org/app", "live_bytes": "1024"}`
	usageSecret = `{"kind": "repository", "id": "SECRET", "name": "secret/x", "live_bytes": "3000"}`
	usageTotals = `"service": "combine", "fort_totals": {"live_bytes": "4037", "estimated_reclaimable_bytes": "0", "pending_gc_bytes": "0"}`
	usageOps    = `{"service": "combine", "fort_totals_withheld": true, "visible_live_bytes": "1032", "buckets": [` + usageApp + `,
		{"kind": "bundle", "id": "prj_1/app_1", "name": "app_1", "live_bytes": "8"}]}`
)

func TestStorageUsageAPI(t *testing.T) {
	a := newUsageAPI(t, true)
	a.want("root", "", `{`+usageTotals+`, "visible_live_bytes": "4037", "buckets": [`+usageSecret+`, `+usageApp+`,
		{"kind": "bundle", "id": "prj_1/app_2", "name": "app_2", "live_bytes": "9", "estimated_reclaimable_bytes": "0"},
		{"kind": "bundle", "id": "prj_1/app_1", "name": "app_1", "live_bytes": "8", "estimated_reclaimable_bytes": "0"}]}`)
	a.want("root", "?bucket_kind=repository", `{`+usageTotals+`, "visible_live_bytes": "4037", "buckets": [`+usageSecret+`, `+usageApp+`]}`)
	a.want("root", "?bucket_kind=channel", `{`+usageTotals+`, "visible_live_bytes": "4037"}`)
	a.want("ops", "", usageOps)
	a.want("bot", "", `{"service": "combine", "fort_totals_withheld": true, "visible_live_bytes": "0"}`)
	// The totals come with the right to them, whatever else the caller may read.
	if got := a.body("kazw", ""); !strings.Contains(got, `"fort_totals":{"live_bytes":"4037"`) {
		t.Errorf("policy administrator: %s", got)
	}
	if w := a.get("nobody", ""); w.Code != 401 {
		t.Errorf("not signed in = %d", w.Code)
	}
	for _, q := range []string{"?page_size=-1", "?page_size=x", "?page_size=1&page_size=2", "?page_token=x", "?a=%zz"} {
		if w := a.get("root", q); w.Code != 400 || !strings.Contains(w.Body.String(), "invalid_request") {
			t.Errorf("%s = %d: %s", q, w.Code, w.Body)
		}
	}
}

// ops may promote app_1, but not see that app_2 has one of its files too.
func TestStorageUsageAPIHidesReferences(t *testing.T) {
	for _, shared := range []bool{true, false} {
		newUsageAPI(t, shared).want("ops", "", usageOps)
	}
}

func TestStorageUsageAPIPages(t *testing.T) {
	a := newUsageAPI(t, true)
	next := func(user, query string) string {
		t.Helper()
		var u commonv1.StorageUsage
		if err := wire.Unmarshal(a.get(user, query).Body.Bytes(), &u); err != nil || len(u.GetBuckets()) != 1 {
			t.Fatalf("%s %s: %v, %v", user, query, &u, err)
		}
		return url.QueryEscape(u.GetNextPageToken())
	}
	token := next("root", "?page_size=1&bucket_kind=repository")
	if last := next("root", "?page_size=1&bucket_kind=repository&page_token="+token); token == "" || last != "" {
		t.Errorf("tokens = %q, %q; want two pages", token, last)
	}
	for _, c := range [][2]string{{"ops", "&bucket_kind=repository"}, {"root", "&bucket_kind=bundle"}, {"root", ""}} {
		if w := a.get(c[0], "?page_token="+token+c[1]); w.Code != 400 {
			t.Errorf("token of root for repositories as %s with %q = %d, want 400", c[0], c[1], w.Code)
		}
	}
}

func TestStorageUsageAPIIncomplete(t *testing.T) {
	a := newUsageAPI(t, true)
	if err := os.RemoveAll(a.bare("secret/x")); err != nil {
		t.Fatal(err)
	}
	a.want("root", "?bucket_kind=repository", `{"service": "combine", "incomplete": true, "incomplete_reason": "STORAGE_INCOMPLETE_REASON_STORAGE_UNAVAILABLE",
		"fort_totals": {"estimated_reclaimable_bytes": "0", "pending_gc_bytes": "0"},
		"buckets": [`+usageApp+`, {"kind": "repository", "id": "SECRET", "name": "secret/x"}]}`)
	a.want("ops", "", usageOps)
}

// everyonesAppState has 10 bytes in prj_1/app_9 for each of these subjects.
type everyonesAppState []string

func (s everyonesAppState) AppStateUsage(context.Context) (*storageusage.AppStateUsage, error) {
	u := &storageusage.AppStateUsage{Users: make(map[string]storageusage.UserAppState), Pending: new(int64)}
	for _, id := range s {
		u.Users[id] = storageusage.UserAppState{Apps: map[storageusage.App]int64{{ProjectID: "prj_1", ID: "app_9"}: 10}, Size: 10}
	}
	return u, nil
}

// Only a person who signed in sees app state, and only their own. Other credentials
// may have the same subject.
func TestStorageUsageAPIAppState(t *testing.T) {
	const (
		state  = `{"kind": "app_state", "id": "prj_1/app_9", "name": "app_9", "live_bytes": "10"}`
		own    = `"visible_live_bytes": "10", "buckets": [` + state + `]}`
		none   = `"visible_live_bytes": "0"}`
		scoped = `{"service": "combine", "fort_totals_withheld": true, `
		// 4037 and 10 of each of the 6 subjects.
		totals = `{"service": "combine", "fort_totals": {"live_bytes": "4097", "estimated_reclaimable_bytes": "0", "pending_gc_bytes": "0"}, `
		// What administrators see besides their own app state.
		repos = `"buckets": [` + usageSecret + `, ` + usageApp + `, `
		apps  = `{"kind": "bundle", "id": "prj_1/app_2", "name": "app_2", "live_bytes": "9", "estimated_reclaimable_bytes": "0"},
			{"kind": "bundle", "id": "prj_1/app_1", "name": "app_1", "live_bytes": "8", "estimated_reclaimable_bytes": "0"}]}`
	)
	a := newUsageAPI(t, true)
	a.usage.SetAppState(everyonesAppState{"person-1", "sub-adm", "sub-kazw", "robot", "service-flow", "someone else"})
	for user, want := range map[string]string{
		"person-1":     scoped + own,
		"person-2":     scoped + none,
		"robot":        scoped + none,
		"service-flow": scoped + none,
	} {
		a.want(user, "", want)
		a.want(user, "?bucket_kind=app_state", want)
	}
	a.want("adm", "", totals+`"visible_live_bytes": "4047", `+repos+state+`, `+apps)
	a.want("adm", "?bucket_kind=app_state", totals+`"visible_live_bytes": "4047", "buckets": [`+state+`]}`)
	// The token of kazw doesn't say that it is a person's.
	a.want("kazw", "", totals+`"visible_live_bytes": "4037", `+repos+apps)
	a.want("kazw", "?bucket_kind=app_state", totals+`"visible_live_bytes": "4037"}`)
}
