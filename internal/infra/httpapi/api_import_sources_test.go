package web

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credfile"
	"github.com/Work-Fort/Combine/internal/infra/credgit"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	"github.com/Work-Fort/Combine/internal/infra/publicgit"
	"github.com/Work-Fort/Combine/tests/gitsource"
)

const (
	// markerToken is a made-up token that must not show up anywhere.
	markerToken = "made-up-MARKER-4711-of-person-1"
	otherToken  = "made-up-MARKER-4711-of-person-2"
	privateName = "acme/private"
)

// TestMain also is the credential helper that git runs.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "git-credential-helper" {
		if err := credgit.RunHelper(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// privateForge is a forge like GitHub with acme/private, which only the tokens above
// can read.
type privateForge struct {
	src *gitsource.Server
	api *httptest.Server
	// credDir has the key and the mark. Empty means that no key is configured.
	credDir string
	sources *provisioning.PrivateSources

	mu       sync.Mutex
	revoked  bool
	repoID   int
	calls    []string // to the API, with what they had as a token
	held     chan struct{}
	started  chan struct{}
	redirect string
}

func newPrivateForge(t *testing.T) *privateForge {
	t.Helper()
	f := &privateForge{src: gitsource.New(t), credDir: t.TempDir(), repoID: 500}
	f.src.Add(t, privateName+".git", "hello\n")
	f.api = httptest.NewTLSServer(http.HandlerFunc(f.serveAPI))
	t.Cleanup(f.api.Close)
	f.src.Handle(f.serveGit)
	return f
}

func (f *privateForge) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *privateForge) serveAPI(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.calls = append(f.calls, r.URL.Path+" "+token)
	switch {
	case f.redirect != "":
		http.Redirect(w, r, f.redirect+r.URL.Path, http.StatusFound)
	case f.revoked || token != markerToken && token != otherToken:
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"message": "Bad credentials"}`)
	case r.URL.Path == "/user" && token == markerToken:
		_, _ = io.WriteString(w, `{"id": 1, "login": "person-one"}`)
	case r.URL.Path == "/user":
		_, _ = io.WriteString(w, `{"id": 2, "login": "person-two"}`)
	case r.URL.Path == "/repos/"+privateName, r.URL.Path == fmt.Sprintf("/repositories/%d", f.repoID):
		_, _ = fmt.Fprintf(w, `{"id": %d, "name": "private", "owner": {"login": "acme"}, "private": true, "visibility": "private",
			"default_branch": "trunk", "permissions": {"pull": true, "push": false}}`, f.repoID)
	default:
		w.WriteHeader(404)
		_, _ = io.WriteString(w, `{"message": "Not Found"}`)
	}
}

func (f *privateForge) serveGit(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/"+privateName) {
		return false
	}
	user, token, _ := r.BasicAuth()
	f.mu.Lock()
	ok := !f.revoked && user == "x-access-token" && (token == markerToken || token == otherToken)
	held, started := f.held, f.started
	f.mu.Unlock()
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(401)
		return true
	}
	if held != nil && r.Method == http.MethodPost {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-held:
		case <-r.Context().Done():
			return true
		}
	}
	return false
}

// hold keeps the content back until release. started gets a value once somebody
// wants it.
func (f *privateForge) hold() (started chan struct{}, release func()) {
	held := make(chan struct{})
	started = make(chan struct{}, 1)
	f.set(func() { f.held, f.started = held, started })
	return started, sync.OnceFunc(func() {
		f.set(func() { f.held = nil })
		close(held)
	})
}

func (f *privateForge) connect(t *testing.T, st domain.Store, dir string, be *backend.Backend, logs io.Writer) *provisioning.PrivateSources {
	t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	files := credfile.Files{DataPath: dir}
	if f.credDir != "" {
		files.KeyFile, files.MarkFile = filepath.Join(f.credDir, "key"), filepath.Join(f.credDir, "mark")
	}
	creds := credentials.Start(t.Context(), credentials.Options{
		Store: st, Files: files, Git: credgit.Git{Helper: []string{os.Args[0], "git-credential-helper"}}, Local: true,
		Providers: map[string]credentials.Provider{"github": {Origin: f.src.URL, User: "x-access-token"}}, Logger: log.New(logs),
	})
	t.Cleanup(func() { _ = creds.Close() })
	f.sources = &provisioning.PrivateSources{Credentials: creds, Forge: be.PersonalForge, Source: publicgit.Source{NewTransport: outbound.NewTransport}}
	return f.sources
}

type sourceEnv struct {
	*importEnv
	f *privateForge
}

func newSources(t *testing.T, o importOptions) *sourceEnv {
	t.Helper()
	if o.private == nil {
		o.private = newPrivateForge(t)
	}
	o.src = o.private.src
	return &sourceEnv{newImports(t, o), o.private}
}

func (e *sourceEnv) sourceRequest() *combinev1.CreateImportSourceRequest {
	return &combinev1.CreateImportSourceRequest{SourceUrl: e.src.URL + "/" + privateName, Token: markerToken, TeamId: "team-a"}
}

func (e *sourceEnv) source() string {
	e.t.Helper()
	return answered[combinev1.CreateImportSourceResponse](e.t, e.postAs("person-1", "/import-sources", e.sourceRequest()), 201).GetImportRef()
}

func (e *sourceEnv) withdraw(user, ref string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodDelete, "/api/v1/import-sources/"+ref, nil)
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func (e *sourceEnv) request(ref string) *combinev1.StartImportRequest {
	r := e.importEnv.request()
	r.Source = &combinev1.StartImportRequest_ImportRef{ImportRef: ref}
	return r
}

func (e *sourceEnv) start(ref string) string {
	e.t.Helper()
	return answered[combinev1.StartImportResponse](e.t, e.post("/provisioning/imports", e.request(ref)), 202).GetOperation().GetOperationId()
}

// tokenGone checks that the token of a source is no longer stored, also not
// encrypted.
func (e *sourceEnv) tokenGone(ref string) {
	e.t.Helper()
	src, err := e.st.GetImportSource(e.t.Context(), ref)
	if err != nil {
		e.t.Fatal(err)
	}
	c, err := e.st.LockForgeCredential(e.t.Context(), src.Credential)
	if err != nil || c.State != domain.CredentialEnded || len(c.Secret.Ciphertext) != 0 {
		e.t.Errorf("credential = %+v, %v", c, err)
	}
}

func (e *sourceEnv) unused(ref string) {
	e.t.Helper()
	src, err := e.st.GetImportSource(e.t.Context(), ref)
	if err != nil || src.OperationID != "" {
		e.t.Errorf("source = %+v, %v", src, err)
		return
	}
	if err := e.f.sources.Credentials.Claimable(e.t.Context(), src.Credential, src.Owner); err != nil {
		e.t.Errorf("the source can't be used any more: %v", err)
	}
}

// step runs a step of a vector with real values for those in replace, and returns the
// answer. Refusals and imports are compared with the vector.
func (e *sourceEnv) step(s contractStep, replace map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	var pairs []string
	for from, to := range replace {
		pairs = append(pairs, `"`+from+`"`, `"`+to+`"`)
	}
	body := strings.NewReplacer(pairs...).Replace(string(s.Request))
	if strings.HasSuffix(s.Route, "/provisioning/imports") {
		body = strings.Replace(body, "{", `{"description": "An orbit", `, 1) // wantImported looks for it
	}
	method, path, _ := strings.Cut(s.Route, " ")
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if to := replace[p]; to != "" {
			parts[i] = to
		}
	}
	user, _, _ := strings.Cut(s.Caller, " ")
	var w *httptest.ResponseRecorder
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		req := httptest.NewRequestWithContext(e.t.Context(), method, strings.Join(parts, "/"), strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		w = httptest.NewRecorder()
		e.router.ServeHTTP(w, req)
		if !strings.HasSuffix(path, "/status") || time.Now().After(end) || (!strings.Contains(w.Body.String(), stateRunning.String()) &&
			strings.Contains(w.Body.String(), "staged_disposed_at") == strings.Contains(string(s.Expect.Response), "staged_disposed_at")) {
			break
		}
	}
	e.t.Logf("%s: %d %s", s.Route, w.Code, w.Body)
	if strings.Contains(w.Body.String(), "MARKER") {
		e.t.Error("the token is in the answer")
	}
	if w.Code != s.Expect.HTTPStatus {
		e.t.Fatalf("status %d, want %d", w.Code, s.Expect.HTTPStatus)
	}
	switch {
	case w.Code >= 400:
		var got commonv1.ProvisioningError
		if err := wire.Unmarshal(w.Body.Bytes(), &got); err != nil || !proto.Equal(&got, s.want(e.t)) {
			e.t.Errorf("refusal = %s, want %s", w.Body, s.Expect.Response)
		}
	case strings.Contains(path, "/provisioning/imports"):
		got, want := shownImport(e.t, w.Body.Bytes()), shownImport(e.t, s.Expect.Response)
		id := got.GetOperationId()
		want.OperationId = "op-imp"
		if known := replace["op-imp"]; known != "" && !strings.Contains(string(s.Expect.Response), "op-imp-2") && id != known {
			e.t.Errorf("operation %s, want %s", id, known)
		}
		if want := comparable(want, id, got); !proto.Equal(comparable(got, id, got), want) {
			e.t.Errorf("import = %v, want %v", got, want)
		}
	}
	return w
}

func TestImportSourceContractVectors(t *testing.T) {
	t.Parallel()
	vector := func(id string, o importOptions, run func(e *sourceEnv, steps []contractStep, replace map[string]string)) {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			o.private = newPrivateForge(t)
			e := newSources(t, o)
			replace := map[string]string{"aud-1": e.digest(), "example-not-a-token": markerToken, "https://git.example.test/acme/private": e.src.URL + "/" + privateName}
			run(e, contractVector(t, id), replace)
		})
	}
	opOf := func(w *httptest.ResponseRecorder) string { return shownImport(t, w.Body.Bytes()).GetOperationId() }

	vector("import-private-normal-checks", importOptions{}, func(e *sourceEnv, steps []contractStep, replace map[string]string) {
		_, release := e.f.hold()
		w := e.step(steps[0], replace)
		got := answered[combinev1.CreateImportSourceResponse](e.t, w, 201)
		var want combinev1.CreateImportSourceResponse
		if err := wire.Unmarshal(steps[0].Expect.Response, &want); err != nil {
			e.t.Fatal(err)
		}
		// The forge of this test has other IDs and tells its default branch.
		want.Source.SourceRepoId, want.Source.AccountId, want.Source.DefaultBranch = "500", "1", "trunk"
		if !proto.Equal(got.GetSource(), want.GetSource()) || got.GetImportRef() == "" {
			e.t.Errorf("source = %v, want %v", got, &want)
		}
		if left := time.Until(got.GetExpiresAt().AsTime()); left > time.Hour || left < 59*time.Minute {
			e.t.Errorf("expires in %s", left)
		}
		replace["imp-1"] = got.GetImportRef()
		replace["op-imp"] = opOf(e.step(steps[1], replace))
		release()
		e.step(steps[2], replace)
		e.wantImported()
		e.tokenGone(replace["imp-1"])
	})

	vector("import-ref-one-error", importOptions{}, func(e *sourceEnv, steps []contractStep, replace map[string]string) {
		replace["imp-used"] = e.source()
		used := e.request(replace["imp-used"])
		used.Context.RunId, used.IdempotencyKey, used.Name = "run-0", "k-0", "comet"
		id := answered[combinev1.StartImportResponse](e.t, e.post("/provisioning/imports", used), 202).GetOperation().GetOperationId()
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if i, err := e.st.LockImport(e.t.Context(), id); err != nil || i.State == domain.ImportPublished {
				break
			}
			if time.Now().After(end) {
				e.t.Fatal("not published")
			}
		}
		other := e.sourceRequest()
		other.Token = otherToken
		e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"), hiveTeam("team-b", 2, 0, "prj-of-team-b"))
		replace["imp-of-person-2"] = answered[combinev1.CreateImportSourceResponse](e.t, e.postAs("person-2", "/import-sources", other), 201).GetImportRef()
		e.f.sources.Lifetime = 50 * time.Millisecond
		replace["imp-expired"] = e.source()
		e.f.sources.Lifetime = 0
		time.Sleep(60 * time.Millisecond)
		replace["aud-1"] = e.digest()
		var bodies []string
		for _, s := range steps {
			bodies = append(bodies, e.step(s, replace).Body.String())
		}
		// The rest of the reasons.
		withdrawn, team := e.source(), e.sourceRequest()
		answered[combinev1.DeleteImportSourceResponse](e.t, e.withdraw("person-1", withdrawn), 200)
		team.TeamId = "team-b"
		otherTeam := answered[combinev1.CreateImportSourceResponse](e.t, e.postAs("person-1", "/import-sources", team), 201).GetImportRef()
		for i, ref := range []string{withdrawn, otherTeam, "", strings.Repeat("x", 5000)} {
			r := e.request(ref)
			r.IdempotencyKey = fmt.Sprint("k-more-", i)
			w := e.post("/provisioning/imports", r)
			wantRefusal(e.t, w, 422, codeImportRef)
			bodies = append(bodies, w.Body.String())
		}
		if len(slices.Compact(bodies)) != 1 {
			e.t.Errorf("different answers: %q", bodies)
		}
		e.unused(replace["imp-of-person-2"])
		e.unused(otherTeam)
	})

	vector("import-revoked-while-running", importOptions{}, func(e *sourceEnv, steps []contractStep, replace map[string]string) {
		started, release := e.f.hold()
		defer release()
		replace["imp-1"] = e.source()
		replace["op-imp"] = opOf(e.step(steps[0], replace))
		<-started
		w := e.step(steps[1], replace)
		if got := answered[combinev1.DeleteImportSourceResponse](e.t, w, 200); got.GetCancelledOperationId() != replace["op-imp"] || got.GetContentPublished() {
			e.t.Errorf("answer = %v", got)
		}
		e.tokenGone(replace["imp-1"]) // at once
		e.step(steps[2], replace)
		e.nothingVisible("")
		e.wantRepos()
		again := answered[combinev1.DeleteImportSourceResponse](e.t, e.withdraw("person-1", replace["imp-1"]), 200)
		if again.GetCancelledOperationId() != replace["op-imp"] {
			e.t.Errorf("repeated = %v", again)
		}
	})

	vector("import-replay-after-token-deleted", importOptions{}, func(e *sourceEnv, steps []contractStep, replace map[string]string) {
		_, release := e.f.hold()
		replace["imp-1"] = e.source()
		replace["op-imp"] = opOf(e.step(steps[0], replace))
		release()
		e.untilRun(replace["op-imp"], domain.ImportPublished)
		e.tokenGone(replace["imp-1"])
		requests, calls := len(e.src.Requests()), len(e.f.calls)
		e.step(steps[2], replace)
		if len(e.src.Requests()) != requests || len(e.f.calls) != calls {
			e.t.Error("the forge was asked again")
		}
		e.wantImported()
		// Taking it back leaves what is published.
		got := answered[combinev1.DeleteImportSourceResponse](e.t, e.withdraw("person-1", replace["imp-1"]), 200)
		if !got.GetContentPublished() || got.GetRepo() != "orbit" || got.GetCancelledOperationId() != "" {
			e.t.Errorf("answer = %v", got)
		}
		e.wantImported()
		e.step(steps[2], replace)
	})

	vector("import-withdrawn-while-waiting", importOptions{}, func(e *sourceEnv, steps []contractStep, replace map[string]string) {
		started, release := e.f.hold()
		replace["imp-1"] = e.source()
		r := e.request(replace["imp-1"])
		r.Context.StepId = "repository"
		op := answered[combinev1.StartImportResponse](e.t, e.post("/provisioning/imports", r), 202).GetOperation().GetOperationId()
		<-started
		replace["op-imp"], replace["aud-2"] = op, e.grow(10)
		release()
		e.untilRun(op, domain.ImportWaiting)
		e.tokenGone(replace["imp-1"])
		e.nothingVisible(op)
		if got := answered[combinev1.DeleteImportSourceResponse](e.t, e.step(steps[0], replace), 200); got.GetCancelledOperationId() != op {
			e.t.Errorf("answer = %v", got)
		}
		e.step(steps[1], replace)
		e.nothingVisible("")
		e.wantRepos()
	})

	var broken sync.Map
	files := func(f domain.ImportFiles) domain.ImportFiles {
		return importSteps{f, func(step string) error {
			if _, on := broken.Load("disk"); on && step == "before clean" {
				return errors.New("the disk is gone")
			}
			return nil
		}}
	}
	vector("import-replacement-blocked", importOptions{files: files}, func(e *sourceEnv, steps []contractStep, replace map[string]string) {
		// Flow's own steps are calls that start with imp-2 here.
		started, release := e.f.hold()
		replace["imp-1"], replace["imp-2"] = e.source(), e.source()
		r := e.request(replace["imp-1"])
		r.Context.StepId = "repository"
		op := answered[combinev1.StartImportResponse](e.t, e.post("/provisioning/imports", r), 202).GetOperation().GetOperationId()
		replace["op-imp"] = op
		<-started
		next := e.request(replace["imp-2"])
		next.Context.StepId, next.IdempotencyKey = "repository", "k-import-2"
		blocked := func() {
			e.t.Helper()
			w := e.post("/provisioning/imports", next)
			wantRefusal(e.t, w, 409, codeInProgress)
			if !strings.Contains(w.Body.String(), op) {
				e.t.Errorf("answer = %s", w.Body)
			}
			e.unused(replace["imp-2"])
		}
		blocked()
		broken.Store("disk", true)
		// What git gets now is no answer that it understands.
		e.src.Handle(func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(500); return true })
		release()
		e.src.CloseClientConnections()
		e.untilRun(op, domain.ImportFailed)
		blocked()
		broken.Delete("disk")
		last := len(steps) - 1
		status := slices.IndexFunc(steps, func(s contractStep) bool { return strings.HasSuffix(s.Route, "/status") })
		e.step(steps[status], replace)
		e.wantRepos()
		e.tokenGone(replace["imp-1"])
		e.src.Handle(e.f.serveGit)
		replace["aud-2"] = e.digest()
		if second := opOf(e.step(steps[last], replace)); second == op {
			e.t.Error("the same operation")
		} else {
			e.untilRun(second, domain.ImportPublished)
		}
		e.wantImported()
	})
}

// untilRun waits for a state, whatever step the import is of.
func (e *importEnv) untilRun(id string, state domain.ImportState) {
	e.t.Helper()
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		i, err := e.st.LockImport(e.t.Context(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		if i.State == state {
			return
		}
		if i.Final() || time.Now().After(end) {
			e.t.Fatalf("not %s: %+v", state, i)
		}
	}
}

// Every refusal before the token is used sends it nowhere.
func TestImportSourceRefusals(t *testing.T) {
	t.Parallel()
	e := newSources(t, importOptions{})
	elsewhere := gitsource.New(t)
	bad := func(change func(*combinev1.CreateImportSourceRequest)) *combinev1.CreateImportSourceRequest {
		r := e.sourceRequest()
		change(r)
		return r
	}
	address := func(url string) *combinev1.CreateImportSourceRequest {
		return bad(func(r *combinev1.CreateImportSourceRequest) { r.SourceUrl = url })
	}
	for name, c := range map[string]struct {
		user   string
		req    *combinev1.CreateImportSourceRequest
		status int
		code   commonv1.ProvisioningErrorCode
	}{
		"another origin":    {"person-1", address(elsewhere.URL + "/" + privateName), 400, codeInvalid},
		"a similar host":    {"person-1", address("https://127.0.0.1.example.test/" + privateName), 400, codeInvalid},
		"HTTP":              {"person-1", address(strings.Replace(e.src.URL, "https", "http", 1) + "/" + privateName), 400, codeInvalid},
		"a credential":      {"person-1", address(strings.Replace(e.src.URL, "://", "://u:p@", 1) + "/" + privateName), 400, codeInvalid},
		"no repository":     {"person-1", address(e.src.URL + "/acme"), 400, codeInvalid},
		"a longer path":     {"person-1", address(e.src.URL + "/" + privateName + "/../other"), 400, codeInvalid},
		"no token":          {"person-1", bad(func(r *combinev1.CreateImportSourceRequest) { r.Token = "" }), 400, codeInvalid},
		"a token with more": {"person-1", bad(func(r *combinev1.CreateImportSourceRequest) { r.Token += "\r\nX: y" }), 400, codeInvalid},
		"no team":           {"person-1", bad(func(r *combinev1.CreateImportSourceRequest) { r.TeamId = "" }), 400, codeInvalid},
		"an unknown team":   {"person-1", bad(func(r *combinev1.CreateImportSourceRequest) { r.TeamId = "nope" }), 503, codeUnavailable},
		"another team":      {"person-2", bad(func(r *combinev1.CreateImportSourceRequest) { r.TeamId = "team-b" }), 403, codeDenied},
		"a service":         {"service-flow", e.sourceRequest(), 403, codeDenied},
		"an agent":          {"robot", e.sourceRequest(), 403, codeDenied},
	} {
		w := e.postAs(c.user, "/import-sources", c.req)
		if w.Code != c.status || strings.Contains(w.Body.String(), "MARKER") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		wantRefusal(t, w, c.status, c.code)
	}
	if len(e.f.calls) != 0 || len(e.src.Requests()) != 0 || len(elsewhere.Requests()) != 0 {
		t.Errorf("requests: %v %v %v", e.f.calls, e.src.Requests(), elsewhere.Requests())
	}

	// The forge has the last word, and the server's own access is no help.
	missing := address(e.src.URL + "/acme/missing")
	unknown := bad(func(r *combinev1.CreateImportSourceRequest) { r.Token = "made-up-unknown" })
	for _, r := range []*combinev1.CreateImportSourceRequest{missing, unknown} {
		wantRefusal(t, e.postAs("person-1", "/import-sources", r), 403, codeDenied)
	}
	// A redirect to another server gets nothing.
	other := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("followed to %s with %q", r.URL, r.Header.Get("Authorization"))
	}))
	defer other.Close()
	e.f.set(func() { e.f.redirect = other.URL })
	wantRefusal(t, e.postAs("person-1", "/import-sources", e.sourceRequest()), 503, codeUnavailable)
	e.f.set(func() { e.f.redirect = "" })
	for _, call := range e.f.calls {
		if strings.HasSuffix(call, " ") {
			t.Errorf("a request without the person's token: %s", call)
		}
	}
	if live, err := e.st.ListLiveForgeCredentials(t.Context()); err != nil || len(live) != 0 {
		t.Errorf("stored %v, %v", live, err)
	}

	ref := e.source()
	for user, status := range map[string]int{"person-2": 422, "service-flow": 403} {
		if w := e.withdraw(user, ref); w.Code != status {
			t.Errorf("%s: %d %s", user, w.Code, w.Body)
		}
	}
	wantRefusal(t, e.withdraw("person-1", "nope"), 422, codeImportRef)
	e.unused(ref)
}

func TestPreviewImportRef(t *testing.T) {
	t.Parallel()
	e := newSources(t, importOptions{})
	ref := e.source()
	preview := func(ref string) *combinev1.PreviewRepoProvisioningResponse {
		return e.previewed(func(r *combinev1.PreviewRepoProvisioningRequest) {
			r.Source = &combinev1.PreviewRepoProvisioningRequest_ImportRef{ImportRef: ref}
		})
	}
	for range 2 { // it doesn't use it up
		resp := preview(ref)
		if len(resp.GetBlockedReasons()) != 0 || resp.GetSource().GetSourceName() != privateName || resp.GetSource().GetAccountLogin() != "person-one" {
			t.Errorf("preview = %v", resp)
		}
	}
	if resp := preview("nope"); blockedCodes(resp) != "import_ref_invalid@import_ref" || resp.GetSource() != nil {
		t.Errorf("preview = %v", resp)
	}
	e.untilState(e.start(ref), statePublished)
	e.wantImported()
}

// Without a key nothing is accepted, and nothing is stored.
func TestImportSourcesOff(t *testing.T) {
	t.Parallel()
	f := newPrivateForge(t)
	f.credDir = ""
	e := newSources(t, importOptions{private: f})
	w := e.postAs("person-1", "/import-sources", e.sourceRequest())
	wantRefusal(t, w, 503, codeUnavailable)
	if !strings.Contains(w.Body.String(), "no key file") {
		t.Errorf("answer = %s", w.Body)
	}
	wantRefusal(t, e.post("/provisioning/imports", e.request("imp-1")), 503, codeUnavailable)
	if len(f.calls) != 0 {
		t.Errorf("the token was used: %v", f.calls)
	}
}

// The source is the repository and account that were checked, not whatever has the
// name later.
func TestImportSourceChanged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*privateForge){
		"another repository": func(f *privateForge) { f.repoID = 501 },
		"revoked":            func(f *privateForge) { f.revoked = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newSources(t, importOptions{})
			ref := e.source()
			e.f.set(func() { change(e.f) })
			op := e.untilState(e.start(ref), stateFailed)
			if op.GetError().GetCode() != codeUnavailable {
				t.Errorf("import = %v", op)
			}
			if n := len(e.src.Requests()); n != 0 {
				t.Errorf("%d requests to the source", n)
			}
			e.tokenGone(ref)
			e.wantRepos()
		})
	}
}

// Equal starts at the same time are one import, and use one reference.
func TestImportSourceStartsRace(t *testing.T) {
	t.Parallel()
	e := newSources(t, importOptions{})
	req := e.request(e.source())
	answers := make([]*httptest.ResponseRecorder, 8)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Go(func() { answers[i] = e.post("/provisioning/imports", req) })
	}
	wg.Wait()
	ids := map[string]bool{}
	for _, w := range answers {
		ids[answered[combinev1.StartImportResponse](t, w, 202).GetOperation().GetOperationId()] = true
	}
	if len(ids) != 1 {
		t.Errorf("operations = %v", ids)
	}
	for id := range ids {
		e.untilState(id, statePublished)
	}
	e.wantImported()
}

// syncBuffer is a log that several goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type process struct{ args, env []byte }

// laterProcesses returns the processes that started after this one, without those of
// the test's own Git server: CGI gives them the headers of the request.
func laterProcesses(t *testing.T) []process {
	t.Helper()
	started := func(dir string) int {
		stat, _ := os.ReadFile(filepath.Join(dir, "stat"))
		_, rest, _ := strings.Cut(string(stat), ") ")
		n := 0
		if fields := strings.Fields(rest); len(fields) > 19 {
			_, _ = fmt.Sscan(fields[19], &n)
		}
		return n
	}
	mine := started("/proc/self")
	if mine == 0 {
		t.Fatal("the start of this process is unknown")
	}
	var out []process
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		if started(dir) < mine {
			continue
		}
		args, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
		env, _ := os.ReadFile(filepath.Join(dir, "environ"))
		if !bytes.Contains(env, []byte("GATEWAY_INTERFACE=")) {
			out = append(out, process{args, env})
		}
	}
	return out
}

// noMarker searches the logs, all files of the server, and the arguments and
// environment of every process.
func noMarker(t *testing.T, when string, logs *syncBuffer, dirs ...string) {
	t.Helper()
	for _, form := range []string{"MARKER-4711", "TUFSS0VSLTQ3MT", "1BUktFUi00NzEx", "NQVJLRVItNDcxM"} { // plain, and in base64 at each offset
		if strings.Contains(logs.String(), form) {
			t.Errorf("%s: %s is in the log", when, form)
		}
		for _, dir := range dirs {
			files := 0
			_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				files++
				if data, err := os.ReadFile(path); err == nil && bytes.Contains(data, []byte(form)) {
					t.Errorf("%s: %s is in %s", when, form, path)
				}
				return nil
			})
			if files == 0 {
				t.Errorf("%s: no files in %s", when, dir)
			}
		}
		for _, p := range laterProcesses(t) {
			for what, data := range map[string][]byte{"arguments": p.args, "environment": p.env} {
				if bytes.Contains(data, []byte(form)) {
					t.Errorf("%s: %s is in the %s of %q", when, form, what, p.args)
				}
			}
		}
	}
	if logs.String() == "" {
		t.Errorf("%s: nothing was logged", when)
	}
}

func TestImportSourceTokenIsNowhere(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, f *privateForge, dir string, logs *syncBuffer, later time.Duration) *sourceEnv {
		t.Helper()
		return &sourceEnv{startImports(t, openFileStore(t, dir), dir, importOptions{src: f.src, private: f, logs: logs, later: later}), f}
	}
	first := func(t *testing.T) (*sourceEnv, *syncBuffer) {
		t.Helper()
		logs := &syncBuffer{}
		e := start(t, newPrivateForge(t), t.TempDir(), logs, 0)
		e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"))
		e.policy(teamRule, delegationRule("service-flow", "team-a"))
		return e, logs
	}
	t.Run("success", func(t *testing.T) {
		t.Parallel()
		e, logs := first(t)
		started, release := e.f.hold()
		ref := e.source()
		id := e.start(ref)
		<-started
		if !slices.ContainsFunc(laterProcesses(t), func(p process) bool {
			return bytes.Contains(p.args, []byte("\x00fetch\x00")) && bytes.Contains(p.args, []byte(e.src.URL+"/"+privateName))
		}) {
			t.Error("the fetch isn't among the processes")
		}
		noMarker(t, "while git runs", logs, e.dir, e.f.credDir)
		release()
		e.untilState(id, statePublished)
		noMarker(t, "after success", logs, e.dir, e.f.credDir)
		e.tokenGone(ref)
	})
	t.Run("failure", func(t *testing.T) {
		t.Parallel()
		e, logs := first(t)
		// It repeats all that it got, as a broken server might.
		e.src.Handle(func(w http.ResponseWriter, r *http.Request) bool {
			if _, token, ok := r.BasicAuth(); ok {
				http.Error(w, "bad "+token+" "+r.Header.Get("Authorization"), 500)
				return true
			}
			return e.f.serveGit(w, r)
		})
		ref := e.source()
		op := e.untilState(e.start(ref), stateFailed)
		if strings.Contains(op.String(), "MARKER") {
			t.Errorf("import = %v", op)
		}
		noMarker(t, "after a failure", logs, e.dir, e.f.credDir)
		e.tokenGone(ref)
	})
	t.Run("crash", func(t *testing.T) {
		t.Parallel()
		e, logs := first(t)
		started, release := e.f.hold()
		defer release()
		ref := e.source()
		id := e.start(ref)
		<-started
		// What is on the disk when the server is cut off.
		saved, creds := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "creds")
		if err := errors.Join(os.CopyFS(saved, os.DirFS(e.dir)), os.CopyFS(creds, os.DirFS(e.f.credDir))); err != nil {
			t.Fatal(err)
		}
		next := newPrivateForge(t)
		next.src, next.credDir = e.f.src, creds
		again := &syncBuffer{}
		n := start(t, next, saved, again, time.Minute)
		op := n.untilState(id, stateFailed)
		if op.GetError().GetCode() != codeUnavailable {
			t.Errorf("import = %v", op)
		}
		n.sources().Maintain(t.Context())
		n.tokenGone(ref)
		n.wantRepos()
		noMarker(t, "after a crash", again, saved, creds)
		noMarker(t, "before the crash", logs, e.dir)
	})
	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		// A server that stops in order goes on, also with a claim that it never used.
		e, logs := first(t)
		started, release := e.f.hold()
		ref := e.source()
		id := e.start(ref)
		<-started
		e.stop()
		release()
		if err := e.sources().Close(); err != nil {
			t.Fatal(err)
		}
		n := start(t, e.f, e.dir, logs, 0)
		n.untilState(id, statePublished)
		n.wantImported()
		n.tokenGone(ref)
		noMarker(t, "after a restart", logs, e.dir, e.f.credDir)
	})
}

func (e *sourceEnv) sources() *credentials.Service { return e.f.sources.Credentials }
