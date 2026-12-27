package appstate_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/appstate"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/database"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/folder"
	"github.com/Work-Fort/Combine/internal/app/appstate/adapters/httpapi"
)

// What the adapters call their things.
const (
	versionTable  = "app_state_schema_version"
	incompleteDir = "incomplete"
	recordsFile   = "deletions"
	grantHeader   = "Combine-App-State-Grant"
	maxBody       = 64 << 10
	maxIndexBody  = 4 << 20
)

var (
	buildA = strings.Repeat("a", 64)
	buildB = strings.Repeat("b", 64)
)

// rights says which projects each user may use.
type rights map[string]map[string]bool

func (r rights) MayUse(_ context.Context, user, project, _, _ string) (bool, error) {
	if project == "broken" {
		return false, errors.New("secret detail")
	}
	return r[user][project], nil
}

type env struct {
	*testing.T
	m      *appstate.Module
	h      http.Handler
	rights rights
	limits appstate.Limits
	store  *database.Store
	files  *folder.Folder
	dir    string
	dsn    string
	log    *bytes.Buffer
}

// onStores runs fn on SQLite and, if COMBINE_TEST_POSTGRES_DSN names a
// disposable database, on PostgreSQL.
func onStores(t *testing.T, fn func(e *env)) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			dsn := filepath.Join(t.TempDir(), "combine.db")
			if driver == "postgres" {
				if dsn = os.Getenv("COMBINE_TEST_POSTGRES_DSN"); dsn == "" {
					t.Skip("COMBINE_TEST_POSTGRES_DSN not set")
				}
				resetPostgres(t, dsn)
			}
			dir := filepath.Join(t.TempDir(), "app-state")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			fn(open(t, dsn, dir))
		})
	}
}

func resetPostgres(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `DROP TABLE IF EXISTS app_state_invitations, app_state_write_files, app_state_writes,
		app_state_snapshot_files, app_state_snapshots, app_state_objects, app_state_slots, app_state_deletions, `+versionTable); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dsn, dir string) *env {
	t.Helper()
	e := &env{T: t, dir: dir, dsn: dsn, log: &bytes.Buffer{}, limits: appstate.Limits{
		SnapshotFiles: 256, SnapshotBytes: 32 << 20, UserBytes: 512 << 20, TotalBytes: 20 << 30, SlotWritesPerMinute: 30, KeepSnapshots: 10,
		InvitationTTL: 24 * time.Hour,
	}, rights: rights{
		"ann": {"prj_1": true, "prj_2": true},
		"bob": {"prj_1": true},
		"cat": {"prj_1": true},
	}}
	logger := log.New(e.log)
	store, err := database.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	e.store, e.files = store, folder.New(dir, logger)
	m, err := appstate.Open(t.Context(), appstate.Options{
		Store: store, Files: e.files, Access: e.rights, Logger: logger,
		Name: func(_ context.Context, id string) (string, error) {
			return map[string]string{"ann": "Ann A.", "bob": "Bob B."}[id], nil
		},
		Limits: func(context.Context) (appstate.Limits, error) { return e.limits, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	e.files.Recheck = 0
	h, err := httpapi.New(m, httpapi.Options{
		TrustedOrigins: []string{"https://scope.example"},
		User: func(r *http.Request) (string, bool) {
			p := r.Header.Get("Test-User")
			return p, p != ""
		},
		Gateway: func(r *http.Request) bool { return r.Header.Get("Test-Service") == "gateway" },
		Logger:  logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	var tick atomic.Int64
	m.SetClock(func() time.Time { return time.Unix(1_800_000_000+tick.Add(1), 0) })
	e.m, e.h = m, h
	return e
}

func (e *env) postgres() bool { return strings.HasPrefix(e.dsn, "postgres") }

// tables is a connection of the test's own.
func (e *env) tables() *sql.DB {
	e.Helper()
	driver, dsn := "sqlite", e.dsn+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	if e.postgres() {
		driver, dsn = "pgx", e.dsn
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		e.Fatal(err)
	}
	e.Cleanup(func() { _ = db.Close() })
	return db
}

// object is where the folder has a content of a user.
func (e *env) object(user, sha string) string {
	return filepath.Join(e.dir, "objects", sum(user), sha[:2], sha)
}

type header map[string]string

func (e *env) call(user, method, path, body string, extra header) (int, string) {
	e.Helper()
	r := httptest.NewRequestWithContext(e.Context(), method, "/combine/v1/app-state/user/"+path, strings.NewReader(body))
	r.Header.Set("Test-User", user)
	r.Header.Set("Content-Type", "application/json")
	for k, v := range extra {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (e *env) ok(user, method, path, body string, into proto.Message) {
	e.Helper()
	code, resp := e.call(user, method, path, body, nil)
	if code != http.StatusOK {
		e.Fatalf("%s: %s %s = %d: %s", user, method, path, code, resp)
	}
	if err := wire.Unmarshal([]byte(resp), into); err != nil {
		e.Fatalf("%s: %v", resp, err)
	}
}

// refused returns the body, and checks the status and code.
func (e *env) refused(user, method, path, body string, status int, code string) string {
	e.Helper()
	got, resp := e.call(user, method, path, body, nil)
	var se combinev1.AppStateError
	if err := wire.Unmarshal([]byte(resp), &se); err != nil || got != status || se.GetCode() != code {
		e.Errorf("%s: %s %s = %d %s, want %d %s", user, method, path, got, resp, status, code)
	}
	return resp
}

func createBody(project, app, digest, label string) string {
	b, err := wire.Marshal(&combinev1.CreateAppStateSlotRequest{
		Build: &combinev1.AppStateBuild{ProjectId: project, AppId: app, BundleDigest: digest}, Label: label,
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (e *env) create(user, project, app, digest, label string) *combinev1.AppStateSlot {
	e.Helper()
	var resp combinev1.CreateAppStateSlotResponse
	e.ok(user, "POST", "slots", createBody(project, app, digest, label), &resp)
	return resp.GetSlot()
}

func (e *env) labels(user, query string) string {
	e.Helper()
	var resp combinev1.ListAppStateSlotsResponse
	e.ok(user, "GET", "slots?"+query, "", &resp)
	var out []string
	for _, s := range resp.GetSlots() {
		out = append(out, s.GetLabel())
	}
	return strings.Join(out, ",")
}

func TestSlots(t *testing.T) {
	onStores(t, func(e *env) {
		one := e.create("ann", "prj_1", "app1", buildA, "  One 100% ")
		if one.GetId() == "" || one.GetLabel() != "One 100%" || one.GetBuild().GetBundleDigest() != buildA ||
			one.GetCurrentRevision() != 0 || one.GetCreatedAt().AsTime().IsZero() {
			e.Errorf("slot = %v", one)
		}
		e.create("ann", "prj_1", "app1", buildB, "Zwei ÄÖ")
		e.create("ann", "prj_1", "app2", buildA, "three")
		e.create("ann", "prj_2", "app1", buildA, "four")
		e.create("bob", "prj_1", "app1", buildA, "bob's")

		for query, want := range map[string]string{
			"":                              "four,three,Zwei ÄÖ,One 100%",
			"project_id=prj_1":              "three,Zwei ÄÖ,One 100%",
			"project_id=prj_1&app_id=app1":  "Zwei ÄÖ,One 100%",
			"project_id=prj_1&label_query=": "three,Zwei ÄÖ,One 100%",
			"project_id=prj_1&app_id=app1&bundle_digest=" + buildA: "One 100%",
			"label_query=" + url.QueryEscape("äö"):                 "Zwei ÄÖ",
			"label_query=" + url.QueryEscape("0%"):                 "One 100%",
			"label_query=" + url.QueryEscape("%"):                  "One 100%",
			"label_query=_":                                        "",
			"label_query=bob":                                      "",
			"project_id=prj_3":                                     "",
			"conflicts_only=true":                                  "",
		} {
			if got := e.labels("ann", query); got != want {
				e.Errorf("list %q = %q, want %q", query, got, want)
			}
		}

		var renamed combinev1.RenameAppStateSlotResponse
		e.ok("ann", "PATCH", "slots/"+one.GetId(), `{"label":"Eins"}`, &renamed)
		if s := renamed.GetSlot(); s.GetLabel() != "Eins" || !s.GetUpdatedAt().AsTime().After(one.GetUpdatedAt().AsTime()) ||
			!proto.Equal(s.GetCreatedAt(), one.GetCreatedAt()) || !proto.Equal(s.GetBuild(), one.GetBuild()) {
			e.Errorf("renamed = %v", s)
		}
		if got := e.labels("ann", ""); got != "Eins,four,three,Zwei ÄÖ" {
			e.Errorf("after rename = %q", got)
		}
		if got := e.labels("ann", "label_query=eins"); got != "Eins" {
			e.Errorf("search for the new label = %q", got)
		}

		e.ok("ann", "DELETE", "slots/"+one.GetId(), "", &combinev1.DeleteAppStateSlotResponse{})
		if got := e.labels("ann", ""); got != "four,three,Zwei ÄÖ" {
			e.Errorf("after delete = %q", got)
		}
		e.refused("ann", "DELETE", "slots/"+one.GetId(), "", http.StatusNotFound, "not_found")
	})
}

func TestOtherUsersSlot(t *testing.T) {
	onStores(t, func(e *env) {
		s := e.create("ann", "prj_1", "app1", buildA, "Ann's")
		for _, c := range []struct{ method, body string }{{"PATCH", `{"label":"mine"}`}, {"DELETE", ""}} {
			theirs := e.refused("bob", c.method, "slots/"+s.GetId(), c.body, http.StatusNotFound, "not_found")
			missing := e.refused("bob", c.method, "slots/no-such-slot", c.body, http.StatusNotFound, "not_found")
			if theirs != missing {
				e.Errorf("%s tells another user's slot from a missing one: %s, %s", c.method, theirs, missing)
			}
		}
		if got := e.labels("bob", ""); got != "" {
			e.Errorf("bob sees %q", got)
		}
		if got := e.labels("ann", ""); got != "Ann's" {
			e.Errorf("ann sees %q", got)
		}
	})
}

// Nothing in a request can choose the user.
func TestUserComesFromSignIn(t *testing.T) {
	onStores(t, func(e *env) {
		s := e.create("ann", "prj_1", "app1", buildA, "Ann's")
		body := strings.TrimSuffix(createBody("prj_1", "app1", buildA, "forged"), "}") + `,"user_id":"ann","user_id":"ann"}`
		e.ok("bob", "POST", "slots?user_id=ann&user_id=ann", body, &combinev1.CreateAppStateSlotResponse{})
		if got := e.labels("ann", ""); got != "Ann's" {
			e.Errorf("ann has %q", got)
		}
		if got := e.labels("bob", "user_id=ann&user_id=ann"); got != "forged" {
			e.Errorf("bob sees %q", got)
		}
		for _, c := range [][2]string{{"GET", "slots"}, {"POST", "slots"}, {"PATCH", "slots/" + s.GetId()}, {"DELETE", "slots/" + s.GetId()}} {
			e.refused("", c[0], c[1], "{}", http.StatusForbidden, "forbidden")
		}
	})
}

func TestUseAccess(t *testing.T) {
	onStores(t, func(e *env) {
		e.refused("bob", "POST", "slots", createBody("prj_2", "app1", buildA, "x"), http.StatusNotFound, "not_found")
		if resp := e.refused("bob", "POST", "slots", createBody("broken", "app1", buildA, "x"), http.StatusInternalServerError, "internal"); strings.Contains(resp, "secret") {
			e.Errorf("the answer has the cause: %s", resp)
		}

		// Ann keeps control of her slots after losing access.
		s := e.create("ann", "prj_1", "app1", buildA, "Ann's")
		delete(e.rights, "ann")
		e.refused("ann", "POST", "slots", createBody("prj_1", "app1", buildA, "x"), http.StatusNotFound, "not_found")
		if got := e.labels("ann", "project_id=prj_1"); got != "Ann's" {
			e.Errorf("list without access = %q", got)
		}
		e.ok("ann", "DELETE", "slots/"+s.GetId(), "", &combinev1.DeleteAppStateSlotResponse{})

		e.m.SetAccess(nil)
		e.refused("bob", "POST", "slots", createBody("prj_1", "app1", buildA, "x"), http.StatusNotFound, "not_found")
	})
}

func TestPaging(t *testing.T) {
	onStores(t, func(e *env) {
		// Equal times, so that the ID has to break ties.
		e.m.SetClock(func() time.Time { return time.Unix(1_800_000_000, 0) })
		for i := range 25 {
			e.create("ann", "prj_1", "app1", buildA, fmt.Sprintf("s%d", i))
			e.create("bob", "prj_1", "app1", buildA, "bob's")
		}
		seen, token, pages := map[string]bool{}, "", 0
		for {
			var resp combinev1.ListAppStateSlotsResponse
			e.ok("ann", "GET", "slots?project_id=prj_1&page_size=10&page_token="+token, "", &resp)
			pages++
			for _, s := range resp.GetSlots() {
				if seen[s.GetId()] || s.GetLabel() == "bob's" {
					e.Errorf("unexpected slot %v", s)
				}
				seen[s.GetId()] = true
			}
			if token = resp.GetNextPageToken(); token == "" || pages > 5 {
				break
			}
			// A token gives no access to its owner's slots.
			if got := strings.ReplaceAll(e.labels("bob", "page_token="+token), "bob's", ""); strings.Trim(got, ",") != "" {
				e.Errorf("bob sees %q with ann's page token", got)
			}
		}
		if len(seen) != 25 || pages != 3 {
			e.Errorf("%d slots on %d pages, want 25 on 3", len(seen), pages)
		}
		var exact combinev1.ListAppStateSlotsResponse
		e.ok("ann", "GET", "slots?page_size=25", "", &exact)
		if len(exact.GetSlots()) != 25 || exact.GetNextPageToken() != "" {
			e.Errorf("full last page: %d slots, token %q", len(exact.GetSlots()), exact.GetNextPageToken())
		}
	})
}

func TestInvalidRequests(t *testing.T) {
	onStores(t, func(e *env) {
		s := e.create("ann", "prj_1", "app1", buildA, strings.Repeat("ü", appstate.MaxLabelLength))
		for _, body := range []string{
			"", "[]", "{}",
			createBody("", "app1", buildA, "x"),
			createBody("prj_1", "", buildA, "x"),
			createBody("prj_1", "app1", "", "x"),
			createBody("prj_1", "app1", strings.ToUpper(buildA), "x"),
			createBody("prj_1", "app1", buildA, " "),
			createBody("prj_1", "app1", buildA, "a\x00b"),
			createBody("prj_1", "app1", buildA, "a\nb"),
			createBody("prj_1", "app1", buildA, strings.Repeat("ü", appstate.MaxLabelLength+1)),
			createBody("prj_1\x00", "app1", buildA, "x"),
		} {
			e.refused("ann", "POST", "slots", body, http.StatusBadRequest, "invalid_request")
		}
		e.refused("ann", "POST", "slots", createBody("prj_1", "app1", buildA, strings.Repeat("x", maxBody)), http.StatusRequestEntityTooLarge, "invalid_request")
		e.refused("ann", "PATCH", "slots/"+s.GetId(), `{"label":""}`, http.StatusBadRequest, "invalid_request")
		for _, q := range []string{
			"app_id=app1", "bundle_digest=" + buildA, "project_id=p&bundle_digest=" + buildA,
			"page_size=-1", "page_size=x", "conflicts_only=x", "page_token=x", "page_token=!",
			"label_query=%00", "project_id=%ff", "label_query=%zz",
		} {
			e.refused("ann", "GET", "slots?"+q, "", http.StatusBadRequest, "invalid_request")
		}
		e.refused("ann", "POST", "delete-everything", "{}", http.StatusNotFound, "not_found")
	})
}

func TestCrossSiteRequests(t *testing.T) {
	onStores(t, func(e *env) {
		s := e.create("ann", "prj_1", "app1", buildA, "Ann's")
		body := createBody("prj_1", "app1", buildA, "x")
		for name, c := range map[string]struct {
			h    header
			want int
		}{
			"same origin":      {header{"Sec-Fetch-Site": "same-origin", "Origin": "https://fort.example"}, http.StatusOK},
			"trusted origin":   {header{"Sec-Fetch-Site": "cross-site", "Origin": "https://scope.example"}, http.StatusOK},
			"no browser":       {nil, http.StatusOK},
			"cross site":       {header{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, http.StatusForbidden},
			"app on same site": {header{"Sec-Fetch-Site": "same-site", "Origin": "https://app.scope.example"}, http.StatusForbidden},
			"opaque origin":    {header{"Origin": "null"}, http.StatusForbidden},
			"old browser":      {header{"Origin": "https://evil.example"}, http.StatusForbidden},
			"HTML form":        {header{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		} {
			if got, resp := e.call("ann", "POST", "slots", body, c.h); got != c.want {
				e.Errorf("%s: create = %d %s, want %d", name, got, resp, c.want)
			}
		}
		evil := header{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}
		for _, method := range []string{"PATCH", "DELETE"} {
			if got, _ := e.call("ann", method, "slots/"+s.GetId(), `{"label":"x"}`, evil); got != http.StatusForbidden {
				e.Errorf("cross-site %s = %d", method, got)
			}
		}
	})
}

func TestStorageFolder(t *testing.T) {
	onStores(t, func(e *env) {
		if p := e.m.StorageProblem(); p != "" {
			e.Fatalf("problem = %q", p)
		}
		entries, err := os.ReadDir(e.dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != incompleteDir {
			e.Errorf("the check left %v, %v", entries, err)
		}
		if left, err := os.ReadDir(filepath.Join(e.dir, incompleteDir)); err != nil || len(left) != 0 {
			e.Errorf("the check left %v, %v", left, err)
		}
		kept := e.create("ann", "prj_1", "app1", buildA, "kept")

		if err := os.RemoveAll(e.dir); err != nil {
			e.Fatal(err)
		}
		if p := e.m.StorageProblem(); !strings.Contains(p, "missing") || strings.Contains(p, e.dir) {
			e.Errorf("missing folder: %q", p)
		}
		if _, err := os.Stat(e.dir); err == nil {
			e.Error("the missing folder was created")
		}
		e.refused("ann", "POST", "slots", createBody("prj_1", "app1", buildA, "x"), http.StatusServiceUnavailable, "storage_unavailable")
		if n := strings.Count(e.log.String(), "folder is missing"); n != 1 {
			e.Errorf("logged %d times:\n%s", n, e.log)
		}
		e.ok("ann", "DELETE", "slots/"+kept.GetId(), "", &combinev1.DeleteAppStateSlotResponse{})

		if err := os.WriteFile(e.dir, nil, 0o600); err != nil {
			e.Fatal(err)
		}
		if p := e.m.StorageProblem(); !strings.Contains(p, "not a folder") {
			e.Errorf("a file as folder: %q", p)
		}
		if err := errors.Join(os.Remove(e.dir), os.Mkdir(e.dir, 0o500)); err != nil {
			e.Fatal(err)
		}
		if os.Geteuid() != 0 { // root may write anywhere
			if p := e.m.StorageProblem(); !strings.Contains(p, "not writable") {
				e.Errorf("read-only folder: %q", p)
			}
		}
		if err := os.Chmod(e.dir, 0o700); err != nil {
			e.Fatal(err)
		}
		e.create("ann", "prj_1", "app1", buildA, "back")
	})
}

// The module starts without its folder, and says so at once.
func TestOpenWithoutFolder(t *testing.T) {
	e := open(t, filepath.Join(t.TempDir(), "combine.db"), filepath.Join(t.TempDir(), "none"))
	if !strings.Contains(e.log.String(), "folder is missing") {
		t.Errorf("log = %s", e.log)
	}
}

func TestReopenKeepsSlots(t *testing.T) {
	dsn, dir := filepath.Join(t.TempDir(), "combine.db"), t.TempDir()
	e := open(t, dsn, dir)
	e.create("ann", "prj_1", "app1", buildA, "kept")
	if err := e.m.Close(); err != nil {
		t.Fatal(err)
	}
	if got := open(t, dsn, dir).labels("ann", ""); got != "kept" {
		t.Errorf("slots after reopening = %q", got)
	}
}

func TestOpenNeedsUser(t *testing.T) {
	if _, err := httpapi.New(open(t, filepath.Join(t.TempDir(), "combine.db"), t.TempDir()).m, httpapi.Options{Logger: log.New(io.Discard)}); err == nil {
		t.Error("opened without a way to tell who is calling")
	}
}
