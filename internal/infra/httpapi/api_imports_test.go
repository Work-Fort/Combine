package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/github"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	"github.com/Work-Fort/Combine/internal/infra/publicgit"
	"github.com/Work-Fort/Combine/tests/gitsource"
)

const (
	codeConfirm    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED
	codeNotPublic  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_SOURCE_NOT_PUBLIC
	codeLimit      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_LIMIT_EXCEEDED
	codeInProgress = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OPERATION_IN_PROGRESS
	codeImportRef  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IMPORT_REF_INVALID

	stateRunning   = combinev1.ImportState_IMPORT_STATE_RUNNING
	stateWaiting   = combinev1.ImportState_IMPORT_STATE_WAITING_FOR_CONFIRMATION
	statePublished = combinev1.ImportState_IMPORT_STATE_PUBLISHED
	stateFailed    = combinev1.ImportState_IMPORT_STATE_FAILED
	stateCancelled = combinev1.ImportState_IMPORT_STATE_CANCELLED
	stateExpired   = combinev1.ImportState_IMPORT_STATE_EXPIRED
)

type importEnv struct {
	*provisioningEnv
	src   *gitsource.Server
	later atomic.Int64 // how far the clock is ahead
	stop  func()
	key   string // of the start
}

type importOptions struct {
	src *gitsource.Server
	// files and source may put something in between.
	files  func(domain.ImportFiles) domain.ImportFiles
	source func(domain.PublicSource) domain.PublicSource
	limits *domain.ImportLimits
	later  time.Duration
	// private is for sources with a token, and logs gets what the server logs.
	private *privateForge
	logs    io.Writer
}

// startImports starts a server that imports, on what is in st and dir.
func startImports(t *testing.T, st domain.Store, dir string, o importOptions) *importEnv {
	t.Helper()
	e := &importEnv{src: o.src, key: "k-import"}
	var adapters map[string]domain.ForgeAdapter
	e.later.Store(int64(o.later))
	if o.private != nil {
		adapters = map[string]domain.ForgeAdapter{"github": github.Adapter{APIURL: o.private.api.URL, NewTransport: outbound.NewTransport}}
	}
	bc := backend.BackendConfig{UpstreamAllowedHosts: []string{"127.0.0.1"}, UpstreamAllowPrivate: true, UpstreamCACert: o.src.CAFile, ForgeAdapters: adapters}
	e.provisioningEnv = startProvisioningServer(t, st, dir, nil, bc, func(be *backend.Backend, files domain.ImportFiles) *provisioning.Imports {
		im := &provisioning.Imports{
			Files: files, Source: publicgit.Source{NewTransport: outbound.NewTransport}, Access: be.PublicSourceAccess(),
			Limits: be.Settings().ImportLimits, Every: 50 * time.Millisecond,
			Now: func() time.Time { return time.Now().Add(time.Duration(e.later.Load())) },
		}
		if o.files != nil {
			im.Files = o.files(files)
		}
		if o.source != nil {
			im.Source = o.source(im.Source)
		}
		if o.private != nil {
			im.Private = o.private.connect(t, st, dir, be, o.logs)
		}
		if o.limits != nil {
			im.Limits = func(context.Context) (domain.ImportLimits, error) { return *o.limits, nil }
		}
		return im
	}, logWriters(o.logs)...)
	ctx, cancel := context.WithCancel(log.WithContext(context.WithoutCancel(t.Context()), e.logger))
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.service.RunImports(ctx)
	}()
	e.stop = func() { cancel(); <-done }
	t.Cleanup(e.stop)
	return e
}

func logWriters(w io.Writer) []io.Writer {
	if w == nil {
		return nil
	}
	return []io.Writer{w}
}

// opening is held while a store opens, because the migrations have global state.
var opening sync.Mutex

func openImportStore(t *testing.T, dir string) domain.Store {
	t.Helper()
	opening.Lock()
	defer opening.Unlock()
	if dir == "" {
		return openTestStore(t)
	}
	return openFileStore(t, dir)
}

func newImports(t *testing.T, o importOptions) *importEnv {
	t.Helper()
	if o.src == nil {
		o.src = gitsource.New(t)
	}
	e := startImports(t, openImportStore(t, ""), t.TempDir(), o)
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"), hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	return e
}

func (e *importEnv) grow(people int) string {
	e.t.Helper()
	e.setTeams(hiveTeam("team-a", people, 2, "prj-1"), hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	return e.digest()
}

func (e *importEnv) request() *combinev1.StartImportRequest {
	return &combinev1.StartImportRequest{
		Context: execution(), IdempotencyKey: e.key, ProjectId: "prj-1", Name: "orbit", Description: "An orbit",
		Source:            &combinev1.StartImportRequest_PublicUrl{PublicUrl: e.src.URL + "/acme/app.git"},
		MergePolicy:       commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES,
		RequestedAudience: commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM, ExpectedAudienceDigest: e.digest(),
	}
}

func (e *importEnv) start() string {
	e.t.Helper()
	return answered[combinev1.StartImportResponse](e.t, e.post("/provisioning/imports", e.request()), 202).GetOperation().GetOperationId()
}

func (e *importEnv) status(id string) *combinev1.ImportOperation {
	e.t.Helper()
	w := e.post("/provisioning/imports/"+id+"/status", &combinev1.GetImportRequest{Context: execution(), OperationId: id})
	return answered[combinev1.GetImportResponse](e.t, w, 200).GetOperation()
}

func (e *importEnv) cancelCall(id string) *httptest.ResponseRecorder {
	return e.post("/provisioning/imports/"+id+"/cancel", &combinev1.CancelImportRequest{Context: execution(), IdempotencyKey: "k-cancel", OperationId: id})
}

func (e *importEnv) resumeCall(id, digest string) *httptest.ResponseRecorder {
	return e.post("/provisioning/imports/"+id+"/resume", &combinev1.ResumeImportRequest{
		Context: execution(), IdempotencyKey: "k-resume", OperationId: id, RequestedAudience: commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM, ExpectedAudienceDigest: digest,
	})
}

// until waits for ok, at most 15 seconds.
func (e *importEnv) until(id, what string, ok func(*combinev1.ImportOperation) bool) *combinev1.ImportOperation {
	e.t.Helper()
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		op := e.status(id)
		if ok(op) {
			return op
		}
		if time.Now().After(end) {
			e.t.Fatalf("not %s: %v", what, op)
		}
	}
}

func (e *importEnv) untilState(id string, state combinev1.ImportState) *combinev1.ImportOperation {
	e.t.Helper()
	return e.until(id, state.String(), func(op *combinev1.ImportOperation) bool {
		return op.GetState() == state && (state == stateRunning || state == stateWaiting || state == statePublished || op.GetStagedDisposedAt() != nil)
	})
}

// hold keeps the source from sending the content until release is called. started is
// closed once somebody wants it.
func hold(src *gitsource.Server) (started chan struct{}, release func()) {
	started, held := make(chan struct{}), make(chan struct{})
	var begin sync.Once
	src.Handle(func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			begin.Do(func() { close(started) })
			select {
			case <-held:
			case <-r.Context().Done():
				return true
			}
		}
		return false
	})
	return started, sync.OnceFunc(func() { close(held) })
}

// waiting returns an import that waits, and the digest of the audience now.
func (e *importEnv) waiting() (string, string) {
	e.t.Helper()
	started, release := hold(e.src)
	id := e.start()
	<-started
	digest := e.grow(10)
	release()
	e.untilState(id, stateWaiting)
	return id, digest
}

// nothingVisible checks that no way of access knows the staged content.
func (e *importEnv) nothingVisible(id string) {
	e.t.Helper()
	e.nothingCreated()
	paths := []string{"/api/v1/repos/orbit", "/orbit.git/info/refs?service=git-upload-pack", "/orbit/info/refs?service=git-upload-pack"}
	staging := filepath.Join(e.dir, "repos", ".provisioning")
	found := 0
	_ = filepath.WalkDir(staging, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && strings.HasSuffix(d.Name(), ".git") {
			found++
			rel, _ := filepath.Rel(filepath.Join(e.dir, "repos"), path)
			paths = append(paths, "/"+rel+"/info/refs?service=git-upload-pack", "/"+strings.TrimSuffix(rel, ".git")+"/info/refs?service=git-upload-pack", "/api/v1/repos/"+strings.TrimSuffix(rel, ".git"))
		}
		return nil
	})
	if id != "" && found == 0 {
		e.t.Error("no staged content")
	}
	for _, path := range paths {
		for _, user := range []string{"person-1", "service-flow", "admin"} {
			req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+user)
			w := httptest.NewRecorder()
			e.router.ServeHTTP(w, req)
			if w.Code < 400 {
				e.t.Errorf("%s can read %s: %d %s", user, path, w.Code, w.Body)
			}
		}
	}
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, "/api/v1/repos", nil)
	req.Header.Set("Authorization", "Bearer person-1")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), "orbit") || strings.Contains(w.Body.String(), "provisioning") {
		e.t.Errorf("listed: %s", w.Body)
	}
}

// wantImported checks the repository and all that belongs to it.
func (e *importEnv) wantImported() {
	e.t.Helper()
	e.wantRepos("orbit")
	repo, err := e.st.GetRepoByName(e.t.Context(), "orbit")
	if err != nil {
		e.t.Fatal(err)
	}
	use, err := e.st.LockRepoUse(e.t.Context(), repo.ID)
	if err != nil || !use.Used || use.Origin.Subject != "person-1" || use.Ceiling != domain.MergeCeiling(commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES) {
		e.t.Errorf("use = %+v, %v", use, err)
	}
	if !repo.Private || repo.ProjectID != "prj-1" || repo.Description != "An orbit" || repo.UpstreamURL != "" {
		e.t.Errorf("repository = %+v", repo)
	}
	dir := e.path("orbit")
	if head := gitsource.Git(e.t, "", "--git-dir", dir, "symbolic-ref", "HEAD"); head != "refs/heads/trunk" {
		e.t.Errorf("HEAD = %s", head)
	}
	if refs := gitsource.Git(e.t, "", "--git-dir", dir, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/feature\nrefs/heads/trunk\nrefs/tags/v1" {
		e.t.Errorf("refs = %s", refs)
	}
	if text := gitsource.Git(e.t, "", "--git-dir", dir, "show", "trunk:README.md"); text != "hello" {
		e.t.Errorf("README = %q", text)
	}
}

// importVectors says for each vector what its steps leave out.
var importVectors = map[string]struct {
	// waiting means that op-imp is there and waits.
	waiting bool
	// events are by the index of the step.
	events map[int]func(*importEnv)
	steps  int
}{
	"import-anonymous-no-credentials":      {steps: 1},
	"import-running-replay":                {steps: 2},
	"import-audience-changed":              {steps: 2, events: map[int]func(*importEnv){1: func(e *importEnv) { e.grow(10) }}},
	"import-confirm-and-resume":            {steps: 1, waiting: true},
	"import-resume-audience-changed-again": {steps: 2, waiting: true, events: map[int]func(*importEnv){0: func(e *importEnv) { e.grow(11) }}},
	"import-resume-replay":                 {steps: 2, waiting: true},
	"import-cancel-after-publish":          {steps: 2, waiting: true},
	"import-resume-after-cancel":           {steps: 2, waiting: true},
	"import-resume-after-expiry": {steps: 1, waiting: true, events: map[int]func(*importEnv){0: func(e *importEnv) {
		e.later.Add(int64(domain.ImportWait))
	}}},
	"import-limit-exceeded":         {steps: 2},
	"repo-audience-members-refused": {steps: 5, waiting: true},
}

// The references of the vectors stand for a public address, which is all that this
// version imports.
func TestImportContractVectors(t *testing.T) {
	t.Parallel()
	for id, v := range importVectors {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			o := importOptions{}
			if id == "import-limit-exceeded" {
				o.limits = &domain.ImportLimits{Bytes: 100, Duration: time.Hour, Running: 1}
			}
			e := newImports(t, o)
			steps := contractVector(t, id)
			replace := map[string]string{"aud-1": e.digest()}
			var op string
			var until *timestamppb.Timestamp
			release := func() {}
			switch {
			case id == "import-anonymous-no-credentials":
				e.src.Handle(func(w http.ResponseWriter, _ *http.Request) bool {
					w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
					w.WriteHeader(401)
					return true
				})
			case v.waiting:
				e.key = "k-of-op-imp"
				op, replace["aud-2"] = e.waiting()
				until = e.status(op).GetStagedUntil()
				if id == "repo-audience-members-refused" {
					// aud-1 is the digest of the team now, and the import is of another step.
					replace["aud-1"] = replace["aud-2"]
				}
			default:
				_, release = hold(e.src)
			}
			requests, ran := len(e.src.Requests()), 0
			for i, s := range steps {
				if event := v.events[i]; event != nil {
					event(e)
					continue
				}
				path, ok := strings.CutPrefix(s.Route, "POST /api/v1")
				if !ok {
					continue // Flow's
				}
				ran++
				var body map[string]any
				if err := json.Unmarshal(s.Request, &body); err != nil {
					t.Fatal(err)
				}
				if d, ok := body["expected_audience_digest"].(string); ok {
					body["expected_audience_digest"] = replace[d]
				}
				if body["import_ref"] != nil || body["public_url"] != nil {
					delete(body, "import_ref")
					body["public_url"] = e.src.URL + "/acme/app.git"
				}
				if body["operation_id"] != nil {
					body["operation_id"] = op
					if v.waiting {
						body["context"].(map[string]any)["step_id"] = execution().StepId
					}
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				path = strings.Replace(path, "op-imp", op, 1)
				if strings.HasSuffix(path, "/status") {
					release()
				}
				var w *httptest.ResponseRecorder
				for end := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
					w = e.raw(s.Caller, path, string(raw))
					if !strings.HasSuffix(path, "/status") || time.Now().After(end) || (!strings.Contains(w.Body.String(), stateRunning.String()) &&
						strings.Contains(w.Body.String(), "staged_disposed_at") == strings.Contains(string(s.Expect.Response), "staged_disposed_at")) {
						break
					}
				}
				t.Logf("step %d: %d %s", i, w.Code, w.Body)
				if s.Expect.HTTPStatus >= 400 {
					wantRefusal(t, w, s.Expect.HTTPStatus, s.want(t).GetCode())
					e.nothingVisible(op)
					continue
				}
				if w.Code != s.Expect.HTTPStatus {
					t.Fatalf("status %d, want %d", w.Code, s.Expect.HTTPStatus)
				}
				if strings.HasSuffix(path, "/preview") {
					continue // TestRepoAudienceContractVectors compares it
				}
				got, want := shownImport(t, w.Body.Bytes()), shownImport(t, s.Expect.Response)
				if op == "" {
					op = got.GetOperationId()
				}
				if got.GetStagedUntil() != nil && until != nil && got.GetStagedUntil().AsTime().After(until.AsTime()) {
					t.Errorf("staged_until moved from %v to %v", until, got.GetStagedUntil())
				}
				if want := comparable(want, op, got); !proto.Equal(comparable(got, op, got), want) {
					t.Errorf("step %d = %v, want %v", i, got, want)
				}
				switch got.GetState() {
				case statePublished:
					e.wantImported()
				case stateWaiting:
					e.nothingVisible(op)
				case stateCancelled, stateExpired, stateFailed:
					e.wantRepos() // and no staged content
				}
			}
			if ran != v.steps {
				t.Errorf("ran %d steps, want %d", ran, v.steps)
			}
			if v.waiting && len(e.src.Requests()) != requests {
				t.Errorf("the source was asked again: %v", e.src.Requests()[requests:])
			}
			for _, h := range e.src.Headers() {
				if h.Get("Authorization") != "" {
					t.Error("a request to the source had a credential")
				}
			}
			release()
		})
	}
}

func (e *provisioningEnv) raw(user, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), "POST", "/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func shownImport(t *testing.T, raw []byte) *combinev1.ImportOperation {
	t.Helper()
	var m combinev1.GetImportResponse // all answers have the same field
	if err := wire.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m.GetOperation()
}

// comparable has what the vectors say, with the IDs and times of got.
func comparable(m *combinev1.ImportOperation, id string, got *combinev1.ImportOperation) *combinev1.ImportOperation {
	out := &combinev1.ImportOperation{OperationId: m.GetOperationId(), State: m.GetState(), Revision: m.GetRevision()}
	if out.OperationId == "op-imp" {
		out.OperationId = id
	}
	if m.GetError() != nil {
		out.Error = &commonv1.ProvisioningError{Code: m.GetError().GetCode()}
	}
	if m.GetStagedUntil() != nil {
		out.StagedUntil = got.GetStagedUntil()
	}
	if m.GetStagedDisposedAt() != nil {
		out.StagedDisposedAt = got.GetStagedDisposedAt()
	}
	if r := m.GetRepo(); r != nil {
		out.Repo = &combinev1.Repo{Id: got.GetRepo().GetId(), Name: r.GetName(), Private: r.GetPrivate()}
	}
	for _, r := range m.GetRetained() {
		r = proto.CloneOf(r)
		r.Id = got.GetRepo().GetId()
		out.Retained = append(out.Retained, r)
	}
	return out
}

func TestImport(t *testing.T) {
	t.Run("published", func(t *testing.T) {
		e := newImports(t, importOptions{})
		id := e.start()
		op := e.untilState(id, statePublished)
		if op.GetRevision() != 1 || op.GetReceivedBytes() == 0 || op.GetRepo().GetName() != "orbit" || op.GetError() != nil {
			t.Errorf("import = %v", op)
		}
		e.wantImported()
		requests := len(e.src.Requests())
		if again := e.start(); again != id {
			t.Errorf("replay = %s, want %s", again, id)
		}
		changed := e.request()
		changed.Name = "comet"
		wantRefusal(t, e.post("/provisioning/imports", changed), 409, codeConflict)
		// The step has its repository.
		changed.IdempotencyKey = "k-2"
		wantRefusal(t, e.post("/provisioning/imports", changed), 409, codeInProgress)
		if len(e.src.Requests()) != requests {
			t.Error("the source was asked again")
		}
		// A cleanup of unused repositories never takes it.
		wantRefusal(t, e.deleteRepo(&combinev1.ConditionalDeleteRepoRequest{
			Context: execution(), IdempotencyKey: "k-clean", RepoId: op.GetRepo().GetId(), ExpectedIdempotencyKey: "k-import", ExpectedRevision: 1,
		}), 409, codeChanged)
		// Even after somebody deleted it, a cancel tells what there was.
		if got := answered[combinev1.CancelImportResponse](t, e.cancelCall(id), 200).GetOperation(); got.GetState() != statePublished || len(got.GetRetained()) != 1 {
			t.Errorf("cancel = %v", got)
		}
	})
	t.Run("refused", func(t *testing.T) {
		type req = combinev1.StartImportRequest
		link := func(change func(string) string) func(*req) {
			return func(r *req) { r.Source = &combinev1.StartImportRequest_PublicUrl{PublicUrl: change(r.GetPublicUrl())} }
		}
		for name, c := range map[string]struct {
			change func(*req)
			status int
			code   commonv1.ProvisioningErrorCode
		}{
			"private is off":   {func(r *req) { r.Source = &combinev1.StartImportRequest_ImportRef{ImportRef: "imp-1"} }, 503, codeUnavailable},
			"contribution":     {func(r *req) { r.Contribution = &combinev1.RepoContribution{} }, 503, codeUnavailable},
			"grant":            {func(r *req) { r.ForgeGrantId = "g" }, 503, codeUnavailable},
			"no source":        {func(r *req) { r.Source = nil }, 400, codeInvalid},
			"HTTP":             {link(func(u string) string { return strings.Replace(u, "https", "http", 1) }), 400, codeInvalid},
			"SSH":              {link(func(string) string { return "ssh://git@127.0.0.1/acme/app.git" }), 400, codeInvalid},
			"file":             {link(func(string) string { return "file:///etc" }), 400, codeInvalid},
			"option":           {link(func(string) string { return "--upload-pack=x" }), 400, codeInvalid},
			"credentials":      {link(func(u string) string { return strings.Replace(u, "://", "://u:p@", 1) }), 400, codeInvalid},
			"parameters":       {link(func(u string) string { return u + "?token=x" }), 400, codeInvalid},
			"no such source":   {link(func(u string) string { return u + "x" }), 422, codeNotPublic},
			"host not allowed": {link(func(u string) string { return strings.Replace(u, "127.0.0.1", "localhost", 1) }), 422, codeNotPublic},
			"no name":          {func(r *req) { r.Name = "" }, 400, codeInvalid},
			"bad name":         {func(r *req) { r.Name = "a b" }, 400, codeInvalid},
			"staging name":     {func(r *req) { r.Name = ".provisioning/x" }, 400, codeInvalid},
			"no project":       {func(r *req) { r.ProjectId = "" }, 400, codeInvalid},
			"no policy":        {func(r *req) { r.MergePolicy = 0 }, 400, codeInvalid},
			"no key":           {func(r *req) { r.IdempotencyKey = "" }, 400, codeInvalid},
			"members":          {func(r *req) { r.RequestedAudience = commonv1.AudienceScope_AUDIENCE_SCOPE_MEMBERS }, 422, codeAudience},
			"other audience":   {func(r *req) { r.ExpectedAudienceDigest = "x" }, 409, codeConfirm},
			"other's project":  {func(r *req) { r.ProjectId = "prj-of-team-b" }, 403, codeDenied},
			"person not in it": {func(r *req) { r.Context.ActorSubject = "person-99" }, 403, codeDenied},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				e := newImports(t, importOptions{})
				r := e.request()
				c.change(r)
				wantRefusal(t, e.post("/provisioning/imports", r), c.status, c.code)
				e.wantRepos()
				if open, err := e.st.ListOpenImports(t.Context()); err != nil || len(open) != 0 {
					t.Errorf("imports = %v, %v", open, err)
				}
				if name != "no such source" && len(e.src.Requests()) != 0 {
					t.Errorf("the source was asked: %v", e.src.Requests())
				}
			})
		}
	})
	t.Run("the source breaks off", func(t *testing.T) {
		e := newImports(t, importOptions{})
		e.src.Handle(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost {
				w.WriteHeader(500)
			}
			return r.Method == http.MethodPost
		})
		if op := e.untilState(e.start(), stateFailed); op.GetError().GetCode() != codeUnavailable {
			t.Errorf("import = %v", op)
		}
		e.wantRepos()
	})
	t.Run("the source becomes private", func(t *testing.T) {
		e := newImports(t, importOptions{})
		e.src.Handle(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				w.WriteHeader(401)
			}
			return r.Method == http.MethodPost
		})
		if op := e.untilState(e.start(), stateFailed); op.GetError().GetCode() != codeNotPublic {
			t.Errorf("import = %v", op)
		}
	})
	t.Run("the name is taken meanwhile", func(t *testing.T) {
		e := newImports(t, importOptions{})
		started, release := hold(e.src)
		id := e.start()
		<-started
		answered[combinev1.ProvisionRepoResponse](t, e.post("/provisioning/repos", e.repoRequest()), 201)
		release()
		if op := e.untilState(id, stateFailed); op.GetError().GetCode() != codeNameTaken {
			t.Errorf("import = %v", op)
		}
		e.wantRepos("orbit")
		if refs := gitsource.Git(t, "", "--git-dir", e.path("orbit"), "for-each-ref"); refs != "" {
			t.Errorf("the other repository got the content: %s", refs)
		}
	})
	t.Run("the person leaves meanwhile", func(t *testing.T) {
		e := newImports(t, importOptions{})
		started, release := hold(e.src)
		id := e.start()
		<-started
		team := hiveTeam("team-a", 9, 2, "prj-1")
		full := team.Members
		team.Members = team.Members[1:]
		e.setTeams(team, e.teams[1])
		release()
		wantRefusal(t, e.post("/provisioning/imports/"+id+"/status", &combinev1.GetImportRequest{Context: execution(), OperationId: id}), 403, codeDenied)
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			i, err := e.st.LockImport(t.Context(), id)
			if err != nil || time.Now().After(end) {
				t.Fatalf("import = %+v, %v", i, err)
			}
			if i.State == domain.ImportFailed && !i.DisposedAt.IsZero() {
				break
			}
		}
		team.Members = full
		e.setTeams(team, e.teams[1])
		if op := e.status(id); op.GetError().GetCode() != codeDenied {
			t.Errorf("import = %v", op)
		}
		e.wantRepos()
	})
	t.Run("a service without imports", func(t *testing.T) {
		e := newProvisioningEnv(t)
		w := e.post("/provisioning/imports", (&importEnv{provisioningEnv: e, src: &gitsource.Server{Server: &httptest.Server{URL: "https://127.0.0.1"}}}).request())
		wantRefusal(t, w, 503, codeUnavailable)
	})
}

func TestImportLimits(t *testing.T) {
	t.Run("time", func(t *testing.T) {
		e := newImports(t, importOptions{limits: &domain.ImportLimits{Bytes: 1 << 30, Duration: 700 * time.Millisecond, Running: 1}})
		_, release := hold(e.src)
		defer release()
		if op := e.untilState(e.start(), stateFailed); op.GetError().GetCode() != codeLimit {
			t.Errorf("import = %v", op)
		}
		e.wantRepos()
	})
	t.Run("at once", func(t *testing.T) {
		e := newImports(t, importOptions{limits: &domain.ImportLimits{Bytes: 1 << 30, Duration: time.Hour, Running: 1}})
		_, release := hold(e.src)
		defer release()
		reqs := make([]*combinev1.StartImportRequest, 5)
		answers := make([]*httptest.ResponseRecorder, len(reqs))
		for i := range reqs {
			reqs[i] = e.request()
			reqs[i].Name, reqs[i].IdempotencyKey, reqs[i].Context.StepId = fmt.Sprint("r", i), fmt.Sprint("k", i), fmt.Sprint("s", i)
		}
		var wg sync.WaitGroup
		for i, r := range reqs {
			wg.Go(func() { answers[i] = e.post("/provisioning/imports", r) })
		}
		wg.Wait()
		started := 0
		for _, w := range answers {
			if w.Code == 202 {
				started++
			} else {
				wantRefusal(t, w, 422, codeLimit)
			}
		}
		if started != 1 {
			t.Errorf("%d imports started", started)
		}
	})
}

// A replacement may start only once nothing of the import before is left.
func TestImportReplacement(t *testing.T) {
	var broken atomic.Bool
	e := newImports(t, importOptions{files: func(f domain.ImportFiles) domain.ImportFiles {
		return importSteps{f, func(step string) error {
			if step == "before clean" && broken.Load() {
				return errors.New("the disk is gone")
			}
			return nil
		}}
	}})
	id, digest := e.waiting()
	broken.Store(true)
	if op := answered[combinev1.CancelImportResponse](t, e.cancelCall(id), 200).GetOperation(); op.GetState() != stateCancelled || op.GetStagedDisposedAt() != nil {
		t.Errorf("cancel = %v", op)
	}
	next := e.request()
	next.IdempotencyKey, next.ExpectedAudienceDigest = "k-import-2", digest
	w := e.post("/provisioning/imports", next)
	wantRefusal(t, w, 409, codeInProgress)
	if !strings.Contains(w.Body.String(), id) {
		t.Errorf("answer = %s", w.Body)
	}
	broken.Store(false)
	e.untilState(id, stateCancelled) // with staged_disposed_at
	second := answered[combinev1.StartImportResponse](t, e.post("/provisioning/imports", next), 202).GetOperation().GetOperationId()
	if second == id {
		t.Error("the same operation")
	}
	e.untilState(second, statePublished)
	e.wantImported()
	if op := e.status(id); op.GetState() != stateCancelled {
		t.Errorf("the first one = %v", op)
	}
}

// Each call about an import needs its own right, and is only for whoever started it.
func TestImportAccess(t *testing.T) {
	e := newImports(t, importOptions{})
	id, digest := e.waiting()
	next := e.request()
	next.Name, next.IdempotencyKey, next.Context.StepId = "comet", "k-2", "s-2"
	calls := map[string]func(user string, c *commonv1.DelegatedExecutionContext) *httptest.ResponseRecorder{
		"import-start": func(u string, c *commonv1.DelegatedExecutionContext) *httptest.ResponseRecorder {
			r := proto.CloneOf(next)
			r.Context.ActorSubject = c.ActorSubject
			return e.postAs(u, "/provisioning/imports", r)
		},
		"import-status": func(u string, c *commonv1.DelegatedExecutionContext) *httptest.ResponseRecorder {
			return e.postAs(u, "/provisioning/imports/"+id+"/status", &combinev1.GetImportRequest{Context: c, OperationId: id})
		},
		"import-cancel": func(u string, c *commonv1.DelegatedExecutionContext) *httptest.ResponseRecorder {
			return e.postAs(u, "/provisioning/imports/"+id+"/cancel", &combinev1.CancelImportRequest{Context: c, OperationId: id, IdempotencyKey: "c"})
		},
		"import-resume": func(u string, c *commonv1.DelegatedExecutionContext) *httptest.ResponseRecorder {
			return e.postAs(u, "/provisioning/imports/"+id+"/resume", &combinev1.ResumeImportRequest{
				Context: c, OperationId: id, IdempotencyKey: "r", RequestedAudience: commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM, ExpectedAudienceDigest: digest,
			})
		},
	}
	good := delegationRule("service-flow", "team-a")
	for name, call := range calls {
		for why, rule := range map[string]string{
			"all others":      strings.Replace(good, "combine:delegate:"+name+`"`, `combine:delegate:repo-preview"`, 1),
			"another team":    delegationRule("service-flow", "team-b"),
			"everything":      `{"repo": "*", "principals": ["service-flow"], "capabilities": ["*"]}`,
			"another service": delegationRule("service-other", "team-a"),
		} {
			t.Log(name, why)
			e.policy(teamRule, rule)
			wantRefusal(t, call("service-flow", execution()), 403, codeDenied)
		}
	}
	e.policy(teamRule, good, delegationRule("service-other", "team-a"))
	for name, call := range calls {
		if name == "import-start" {
			continue
		}
		t.Log(name)
		wantRefusal(t, call("service-other", execution()), 403, codeDenied)
		other := execution()
		other.ActorSubject = "person-2"
		wantRefusal(t, call("service-flow", other), 403, codeDenied)
		other = execution()
		other.StepId = "another"
		wantRefusal(t, call("service-flow", other), 400, codeInvalid)
	}
	unknown := e.post("/provisioning/imports/nope/status", &combinev1.GetImportRequest{Context: execution(), OperationId: "nope"})
	wantRefusal(t, unknown, 403, codeDenied)
	wantRefusal(t, e.post("/provisioning/imports/"+id+"/status", &combinev1.GetImportRequest{Context: execution(), OperationId: "other"}), 400, codeInvalid)
	e.untilState(id, stateWaiting)
	e.nothingVisible(id)
}

// importSteps is steps for imports.
type importSteps struct {
	domain.ImportFiles
	at func(string) error
}

func (s importSteps) Stage(ctx context.Context, op, description, format string) (domain.StagedRepo, error) {
	return steps{s.ImportFiles, s.at}.Stage(ctx, op, description, format)
}

func (s importSteps) Publish(staged domain.StagedRepo, name string) error {
	return steps{s.ImportFiles, s.at}.Publish(staged, name)
}

func (s importSteps) Clean(op string) error { return steps{s.ImportFiles, s.at}.Clean(op) }

func (s importSteps) Seal(op string, staged domain.StagedRepo) error {
	return steps{at: s.at}.around("seal", func() error { return s.ImportFiles.Seal(op, staged) })
}

func (s importSteps) Unpublish(op, name string) error {
	return steps{at: s.at}.around("unpublish", func() error { return s.ImportFiles.Unpublish(op, name) })
}

// sourceSteps calls at before and after the fetch.
type sourceSteps struct {
	domain.PublicSource
	at func(string) error
}

func (s sourceSteps) Fetch(ctx context.Context, a domain.SourceAccess, url string, staged domain.StagedRepo, limit int64, progress func(int64)) error {
	return steps{at: s.at}.around("fetch", func() error { return s.PublicSource.Fetch(ctx, a, url, staged, limit, progress) })
}

// A server that is cut off leaves what is on the disk at that moment. The next one
// starts on a copy of it and goes on.
func TestImportCrash(t *testing.T) {
	t.Parallel()
	src := gitsource.New(t)
	dir := t.TempDir()
	var mu sync.Mutex
	copies := map[string]string{}
	ending := "publish"
	at := func(step string) error {
		mu.Lock()
		defer mu.Unlock()
		if copies[ending+": "+step] != "" || (ending == "cancel" && step != "while waiting" && copies["cancel: while waiting"] == "") {
			return nil
		}
		to := filepath.Join(t.TempDir(), "copy")
		copies[ending+": "+step] = to
		return os.CopyFS(to, os.DirFS(dir))
	}
	o := importOptions{
		src: src, files: func(f domain.ImportFiles) domain.ImportFiles { return importSteps{f, at} },
		source: func(s domain.PublicSource) domain.PublicSource { return sourceSteps{s, at} },
	}
	e := startImports(t, openImportStore(t, dir), dir, o)
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"), hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	ids := map[string]string{"publish": e.start()}
	e.untilState(ids["publish"], statePublished)

	// The same with one that is cancelled while it waits.
	mu.Lock()
	ending, dir = "cancel", t.TempDir()
	mu.Unlock()
	e = startImports(t, openImportStore(t, dir), dir, o)
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"), hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	ids["cancel"], _ = e.waiting()
	if err := at("while waiting"); err != nil {
		t.Fatal(err)
	}
	answered[combinev1.CancelImportResponse](t, e.cancelCall(ids["cancel"]), 200)
	src.Handle(nil)

	for _, want := range []string{
		"publish: before stage", "publish: after stage", "publish: before fetch", "publish: after fetch", "publish: before seal", "publish: after seal",
		"publish: before publish", "publish: after publish", "cancel: while waiting", "cancel: before clean", "cancel: after clean",
	} {
		if copies[want] == "" {
			t.Errorf("no copy %s", want)
		}
	}
	for step, saved := range copies {
		ending, step, _ := strings.Cut(step, ": ")
		t.Run(ending+" "+step, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "copy")
			if err := os.CopyFS(dir, os.DirFS(saved)); err != nil {
				t.Fatal(err)
			}
			id := ids[ending]
			var fetches atomic.Int32
			// The lease of the server that is gone has run out.
			next := startImports(t, openImportStore(t, dir), dir, importOptions{src: src, later: time.Minute, source: func(s domain.PublicSource) domain.PublicSource {
				return sourceSteps{s, func(string) error { fetches.Add(1); return nil }}
			}})
			if err := next.service.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			sealed := slices.Contains([]string{"after seal", "before publish", "after publish", "while waiting"}, step)
			switch i, err := next.st.LockImport(t.Context(), id); {
			case err != nil:
				t.Fatal(err)
			case ending == "publish":
				next.untilState(id, statePublished)
				next.wantImported()
			case i.State == domain.ImportCancelled:
				next.untilState(id, stateCancelled)
				next.wantRepos()
			default:
				next.untilState(id, stateWaiting)
				next.nothingVisible(id)
				next.later.Add(int64(domain.ImportWait))
				next.untilState(id, stateExpired)
				next.wantRepos()
			}
			if sealed && fetches.Load() != 0 {
				t.Error("fetched a second time")
			}
		})
	}
}

// A server that stops gives its imports back, and the next one goes on at once.
func TestImportShutdown(t *testing.T) {
	src, dir := gitsource.New(t), t.TempDir()
	st := openFileStore(t, dir)
	e := startImports(t, st, dir, importOptions{src: src})
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	started, release := hold(src)
	defer release()
	id := e.start()
	<-started
	e.stop()
	if i, err := st.LockImport(t.Context(), id); err != nil || i.State != domain.ImportRunning || i.Worker != "" {
		t.Fatalf("import = %+v, %v", i, err)
	}
	src.Handle(nil)
	next := startImports(t, st, dir, importOptions{src: src})
	next.untilState(id, statePublished)
	next.wantImported()
}

// An import that another server works on is left alone until its lease is over.
func TestImportLease(t *testing.T) {
	src, dir := gitsource.New(t), t.TempDir()
	st := openFileStore(t, dir)
	e := startImports(t, st, dir, importOptions{src: src})
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	started, release := hold(src)
	defer release()
	id := e.start()
	<-started
	other := startImports(t, st, dir, importOptions{src: src})
	time.Sleep(200 * time.Millisecond)
	posts := 0
	for _, r := range src.Requests() {
		if strings.HasPrefix(r, "POST") {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("%d fetches", posts)
	}
	// A cancel through the other one keeps the files for as long as they are used.
	if op := answered[combinev1.CancelImportResponse](t, other.cancelCall(id), 200).GetOperation(); op.GetState() != stateCancelled || op.GetStagedDisposedAt() != nil {
		t.Errorf("cancel = %v", op)
	}
	e.untilState(id, stateCancelled)
	e.wantRepos()
}

// Publishing, cancel, withdrawal and expiry exclude each other.
func TestImportEndingsRace(t *testing.T) {
	t.Parallel()
	type ending struct {
		name string
		do   func(e *importEnv, id, digest string)
		to   combinev1.ImportState
	}
	endings := []ending{
		{"publish", func(e *importEnv, id, digest string) {
			if w := e.resumeCall(id, digest); w.Code != 200 {
				e.t.Errorf("resume = %d %s", w.Code, w.Body)
			}
		}, statePublished},
		{"cancel", func(e *importEnv, id, _ string) {
			if w := e.cancelCall(id); w.Code != 200 {
				e.t.Errorf("cancel = %d %s", w.Code, w.Body)
			}
		}, stateCancelled},
		{"withdraw", func(e *importEnv, id, _ string) {
			if _, err := e.service.WithdrawImport(e.t.Context(), id); err != nil {
				e.t.Errorf("withdraw = %v", err)
			}
		}, stateCancelled},
		{"expiry", func(e *importEnv, id, _ string) {
			e.later.Add(int64(domain.ImportWait))
			e.status(id)
		}, stateExpired},
	}
	check := func(t *testing.T, e *importEnv, id string, may ...combinev1.ImportState) combinev1.ImportState {
		t.Helper()
		op := e.until(id, "over", func(op *combinev1.ImportOperation) bool {
			return op.GetState() == statePublished || op.GetStagedDisposedAt() != nil
		})
		if !slices.Contains(may, op.GetState()) {
			t.Errorf("import = %v, want one of %v", op, may)
		}
		if op.GetState() == statePublished {
			e.wantImported()
			if op.GetStagedDisposedAt() != nil {
				t.Errorf("import = %v", op)
			}
		} else {
			e.wantRepos()
			if op.GetRepo() != nil {
				t.Errorf("import = %v", op)
			}
		}
		return op.GetState()
	}
	for i, a := range endings {
		for _, b := range endings[i+1:] {
			t.Run(a.name+" and "+b.name, func(t *testing.T) {
				t.Parallel()
				won := map[combinev1.ImportState]int{}
				for range 6 {
					e := newImports(t, importOptions{})
					id, digest := e.waiting()
					var wg sync.WaitGroup
					begin := make(chan struct{})
					for _, x := range []ending{a, b} {
						wg.Go(func() { <-begin; x.do(e, id, digest) })
					}
					close(begin)
					wg.Wait()
					won[check(t, e, id, a.to, b.to)]++
				}
				t.Log(won)
			})
			// In each order, the first one stays.
			for _, pair := range [][2]ending{{a, b}, {b, a}} {
				t.Run(pair[0].name+" before "+pair[1].name, func(t *testing.T) {
					t.Parallel()
					e := newImports(t, importOptions{})
					id, digest := e.waiting()
					pair[0].do(e, id, digest)
					pair[1].do(e, id, digest)
					check(t, e, id, pair[0].to)
				})
			}
		}
	}
	// The other ending arrives while the repository is being published by the worker.
	for _, x := range endings[1:] {
		t.Run(x.name+" during publishing", func(t *testing.T) {
			t.Parallel()
			reached, goOn := make(chan struct{}), make(chan struct{})
			var once sync.Once
			e := newImports(t, importOptions{files: func(f domain.ImportFiles) domain.ImportFiles {
				return importSteps{f, func(step string) error {
					if step == "before publish" {
						once.Do(func() { close(reached); <-goOn })
					}
					return nil
				}}
			}})
			id := e.start()
			<-reached
			done := make(chan struct{})
			go func() { defer close(done); x.do(e, id, "") }()
			time.Sleep(50 * time.Millisecond)
			close(goOn)
			<-done
			check(t, e, id, statePublished)
		})
	}
	t.Run("cancel during the fetch", func(t *testing.T) {
		e := newImports(t, importOptions{})
		started, release := hold(e.src)
		defer release()
		id := e.start()
		<-started
		if op := answered[combinev1.CancelImportResponse](t, e.cancelCall(id), 200).GetOperation(); op.GetState() != stateCancelled || op.GetStagedDisposedAt() == nil {
			t.Errorf("cancel = %v", op)
		}
		e.wantRepos()
	})
}

// If the disk fails while an import is published, nothing is half done.
func TestImportPublishFails(t *testing.T) {
	var broken atomic.Bool
	broken.Store(true)
	e := newImports(t, importOptions{files: func(f domain.ImportFiles) domain.ImportFiles {
		return importSteps{f, func(step string) error {
			if step == "after publish" && broken.Load() {
				return errors.New("the disk is gone")
			}
			return nil
		}}
	}})
	id, digest := e.waiting()
	if w := e.resumeCall(id, digest); w.Code < 500 {
		t.Errorf("resume = %d %s", w.Code, w.Body)
	}
	e.untilState(id, stateWaiting)
	e.nothingVisible(id)
	broken.Store(false)
	// The key is free, because nothing happened.
	if op := answered[combinev1.ResumeImportResponse](t, e.resumeCall(id, digest), 200).GetOperation(); op.GetState() != statePublished {
		t.Errorf("resume = %v", op)
	}
	e.wantImported()
}

func TestPreviewSource(t *testing.T) {
	e := newImports(t, importOptions{})
	preview := func(url string) *combinev1.PreviewRepoProvisioningResponse {
		t.Helper()
		return e.previewed(func(r *combinev1.PreviewRepoProvisioningRequest) {
			r.Source = &combinev1.PreviewRepoProvisioningRequest_PublicUrl{PublicUrl: url}
		})
	}
	resp := preview(e.src.URL + "/acme/app.git")
	want := &combinev1.ImportSourceInfo{SourceName: "acme/app", Visibility: combinev1.RepoVisibility_REPO_VISIBILITY_PUBLIC, DefaultBranch: "trunk"}
	if len(resp.GetBlockedReasons()) != 0 || !proto.Equal(resp.GetSource(), want) || resp.GetAudience() == nil {
		t.Errorf("preview = %v", resp)
	}
	for url, blocked := range map[string]string{
		e.src.URL + "/acme/other.git":                              "source_not_public@public_url",
		"https://10.0.0.1/a/b":                                     "source_not_public@public_url",
		"http://127.0.0.1/a/b":                                     "source_invalid@public_url",
		strings.Replace(e.src.URL, "://", "://u:p@", 1) + "/a.git": "source_invalid@public_url",
	} {
		if resp := preview(url); blockedCodes(resp) != blocked || resp.GetSource() != nil {
			t.Errorf("%s: preview = %v", url, resp)
		}
	}
}
