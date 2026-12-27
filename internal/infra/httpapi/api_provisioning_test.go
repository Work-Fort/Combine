package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/repofiles"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
	"github.com/Work-Fort/Combine/tests/testports"
)

const (
	vectorIssuer = "https://id.example.test"

	teamRule = `{"principals": ["*"], "grants": [
		{"permission": "combine:repo:read", "scope": {"repo": "self"}},
		{"permission": "combine:repo:create", "scope": {"repo": "self"}}]}`
)

// delegationRule lets a service act for the people of a team.
func delegationRule(service, team string) string {
	return fmt.Sprintf(`{"principals": [%q], "grants": [
		{"permission": "combine:delegate:repo-preview", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:repo-create", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:import-start", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:import-status", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:import-cancel", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:import-resume", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:webhook-create", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:workflow-publish-branch", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:workflow-pr-open", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:workflow-pr-update", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:workflow-merge", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:workflow-status", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:workflow-revoke-publication", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:repo-conditional-delete", "scope": {"team": %[2]q}},
		{"permission": "combine:delegate:webhook-conditional-delete", "scope": {"team": %[2]q}}]}`, service, team)
}

// provisioningEnv has team-a with person-1 to person-9, agent-1, agent-2 and the
// project prj-1, and team-b with person-1 and prj-of-team-b.
type provisioningEnv struct {
	t      *testing.T
	st     domain.Store
	router http.Handler
	gate   *delegation.Gate
	teams  []domain.Team
	// dir is the data directory.
	dir     string
	files   domain.RepoFiles
	service *provisioning.Service
	logger  *log.Logger
	// next replaces teams in the next refresh, and refreshes counts them.
	next      []domain.Team
	refreshes int
	etag      int
	// agents is what Hive says about single agents.
	agents map[string]domain.HiveAgent
	// routerCtx and routerAuth are what the router was made from.
	routerCtx  context.Context
	routerAuth *HTTPAuth
}

// Agent implements delegation.Agents.
func (e *provisioningEnv) Agent(_ context.Context, id string) (domain.HiveAgent, error) {
	a, ok := e.agents[id]
	if !ok {
		return a, domain.ErrNotFound
	}
	return a, nil
}

func hiveTeam(id string, people, agents int, projects ...string) domain.Team {
	t := domain.Team{ID: id, Slug: id}
	for i := range people {
		t.Members = append(t.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalUser, ID: fmt.Sprintf("person-%d", i+1)}})
	}
	for i := range agents {
		t.Members = append(t.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: fmt.Sprintf("agent-%d", i+1)}})
	}
	for _, p := range projects {
		t.Projects = append(t.Projects, domain.TeamProject{ID: p})
	}
	return t
}

func newProvisioningEnv(t *testing.T, rules ...string) *provisioningEnv {
	t.Helper()
	e := startProvisioningEnv(t, openTestStore(t), t.TempDir(), nil)
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"), hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	if rules == nil {
		rules = []string{teamRule, delegationRule("service-flow", "team-a")}
	}
	e.policy(rules...)
	return e
}

// startProvisioningEnv starts a server on what is in the store and in dir. wrap
// may put something between it and the directories of the repositories.
func startProvisioningEnv(t *testing.T, st domain.Store, dir string, wrap func(domain.RepoFiles) domain.RepoFiles) *provisioningEnv {
	t.Helper()
	return startProvisioningServer(t, st, dir, wrap, backend.BackendConfig{}, nil, nil)
}

// startProvisioningServer is startProvisioningEnv with other backend settings and,
// if they are set, with imports and with logs of what it does.
func startProvisioningServer(t *testing.T, st domain.Store, dir string, wrap func(domain.RepoFiles) domain.RepoFiles, bc backend.BackendConfig,
	imports func(*backend.Backend, domain.ImportFiles) *provisioning.Imports, logs io.Writer, more ...func(context.Context, *provisioningEnv, *provisioning.Config) context.Context,
) *provisioningEnv {
	t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	logger := log.New(logs)
	logger.SetLevel(log.DebugLevel)
	bc.Ports = testports.New(dir)
	e := &provisioningEnv{t: t, st: st, dir: dir}
	cfg := config.DefaultConfig()
	ctx, ha := newPolicyContext(t, cfg, e.st, policy.Bootstrap{HiveTeams: true}, bc, logger)
	cfg.DataPath = dir
	e.logger = logger
	e.gate = delegation.NewGate(delegation.Config{
		Policies: testports.People(policy.ProviderFromContext(ctx), e.st), Store: e.st, Issuer: vectorIssuer, Agents: e,
		Refresh: func(context.Context) error {
			e.refreshes++
			if e.next != nil {
				e.setTeams(e.next...)
				e.next = nil
			}
			return nil
		},
	})
	stored := repofiles.New(dir, repofiles.Git{
		Init: func(ctx context.Context, path, format string) error {
			_, err := git.InitWithRefFormat(ctx, path, true, format)
			return err
		},
		HasRefs: git.HasRefs, HasBranch: git.HasBranch, SetHead: git.SetHead, WriteHooks: hooks.GenerateHooksWithPaths,
	})
	e.files = stored
	files := e.files
	if wrap != nil {
		files = wrap(files)
	}
	var im *provisioning.Imports
	if imports != nil {
		im = imports(backend.FromContext(ctx), stored)
	}
	pc := provisioning.Config{
		Imports: im,
		Gate:    e.gate, Store: e.st, Files: files, Hooks: webhook.Webhooks{}, Forget: backend.FromContext(ctx).Forget,
		RefFormat: func(context.Context) (string, error) { return "files", nil },
	}
	for _, f := range more {
		ctx = f(ctx, e, &pc)
	}
	e.service = provisioning.New(pc)
	e.routerCtx, e.routerAuth = provisioning.WithContext(delegation.WithContext(ctx, e.gate), e.service), ha
	e.router = NewRouter(e.routerCtx, ha)
	return e
}

func (e *provisioningEnv) setTeams(teams ...domain.Team) {
	e.t.Helper()
	e.etag++
	e.teams = teams
	if err := e.st.ReplaceTeamDirectory(e.t.Context(), fmt.Sprint("etag-", e.etag), teams, time.Now()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *provisioningEnv) policy(rules ...string) {
	e.t.Helper()
	p, err := policy.Parse([]byte(`{"combine": [` + strings.Join(rules, ",") + `]}`))
	if err != nil {
		e.t.Fatal(err)
	}
	latest, err := e.st.GetLatestPolicyRevisionNumber(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := policy.Save(e.t.Context(), e.st, p, latest, "test", ""); err != nil {
		e.t.Fatal(err)
	}
}

func (e *provisioningEnv) preview(user, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), "POST", "/api/v1/provisioning/preview", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

// previewed is preview for person-1 of team-a as service-flow, with more fields.
func (e *provisioningEnv) previewed(change func(*combinev1.PreviewRepoProvisioningRequest)) *combinev1.PreviewRepoProvisioningResponse {
	e.t.Helper()
	req := previewRequest()
	if change != nil {
		change(req)
	}
	body, err := wire.Marshal(req)
	if err != nil {
		e.t.Fatal(err)
	}
	w := e.preview("service-flow", string(body))
	if w.Code != http.StatusOK {
		e.t.Fatalf("preview = %d %s", w.Code, w.Body)
	}
	var resp combinev1.PreviewRepoProvisioningResponse
	if err := wire.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		e.t.Fatal(err)
	}
	e.nothingCreated()
	return &resp
}

func (e *provisioningEnv) nothingCreated() {
	e.t.Helper()
	repos, err := e.st.ListRepos(e.t.Context())
	if err != nil || len(repos) != 0 {
		e.t.Errorf("repositories = %v, %v", repos, err)
	}
}

func (e *provisioningEnv) audits() []*domain.DelegationAudit {
	e.t.Helper()
	list, err := e.st.ListDelegationAudit(e.t.Context(), 100)
	if err != nil {
		e.t.Fatal(err)
	}
	return list
}

func previewRequest() *combinev1.PreviewRepoProvisioningRequest {
	return &combinev1.PreviewRepoProvisioningRequest{
		Context: &commonv1.DelegatedPreviewContext{ActorIssuer: vectorIssuer, ActorSubject: "person-1", TeamId: "team-a"},
		Name:    "orbit", ProjectId: "prj-1", RequestedAudience: commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM,
		MergePolicy: commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES,
	}
}

func blockedCodes(resp *combinev1.PreviewRepoProvisioningResponse) string {
	var out []string
	for _, r := range resp.GetBlockedReasons() {
		out = append(out, r.GetCode()+"@"+r.GetField())
	}
	return strings.Join(out, " ")
}

// create does what every call that creates a repository does first, so that tests
// of the audience create nothing.
func (e *provisioningEnv) create(user string, req *combinev1.ProvisionRepoRequest) *delegation.Error {
	claim, refused := delegation.Execution(req.GetContext())
	if refused != nil {
		return refused
	}
	caller := domain.Caller{Subject: user, Username: user, AuthMethod: "mtls", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: user}}
	_, refused = e.gate.ConfirmAudience(e.t.Context(), caller, delegation.Request{
		Operation: delegation.CreateRepo, Claim: claim, ProjectID: req.GetProjectId(), Target: req.GetRepo().GetName(),
	}, req.GetRequestedAudience(), req.GetExpectedAudienceDigest())
	return refused
}

func (s contractStep) want(t *testing.T) *commonv1.ProvisioningError {
	t.Helper()
	var want commonv1.ProvisioningError
	if err := wire.Unmarshal(s.Expect.Response, &want); err != nil {
		t.Fatal(err)
	}
	return &want
}

func wantRefusal(t *testing.T, w *httptest.ResponseRecorder, status int, code commonv1.ProvisioningErrorCode) {
	t.Helper()
	var got commonv1.ProvisioningError
	if err := wire.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != status || got.GetCode() != code {
		t.Errorf("answer = %d %s (%v), want %d %s", w.Code, w.Body, err, status, code)
	}
}

// vectorAsPreview turns a step on another service's route into a preview, with the
// context fields that a preview has. A preview context stays as it is, but then
// the call is one that needs an execution context.
func vectorAsPreview(t *testing.T, s contractStep) string {
	t.Helper()
	var in struct {
		Raw           map[string]string `json:"context"`
		HiveProjectID string            `json:"hive_project_id"`
		Channel       struct {
			ProjectID string `json:"project_id"`
		} `json:"channel"`
	}
	if err := json.Unmarshal(s.Request, &in); err != nil {
		t.Fatal(err)
	}
	req := previewRequest()
	req.Context = &commonv1.DelegatedPreviewContext{ActorIssuer: in.Raw["actor_issuer"], ActorSubject: in.Raw["actor_subject"], TeamId: in.Raw["team_id"]}
	req.ProjectId = in.HiveProjectID + in.Channel.ProjectID
	body, err := wire.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// The refusals that every service shares. Their steps are on routes of other
// services and stand for the same rule here.
func TestDelegationContractVectors(t *testing.T) {
	run := func(id string, step int, caller string, setUp func(*provisioningEnv)) (*provisioningEnv, contractStep) {
		s := contractVector(t, id)[step]
		e := newProvisioningEnv(t)
		if setUp != nil {
			setUp(e)
		}
		w := e.preview(caller, vectorAsPreview(t, s))
		wantRefusal(t, w, s.Expect.HTTPStatus, s.want(t).GetCode())
		e.nothingCreated()
		return e, s
	}
	service := func(s contractStep) string { return strings.Split(s.Caller, ",")[0] }

	t.Run("delegation-issuer-mismatch", func(t *testing.T) {
		e, _ := run("delegation-issuer-mismatch", 0, "service-flow", nil)
		if a := e.audits(); len(a) != 1 || a[0].ActorIssuer != "https://other-id.example.test" || a[0].Result != domain.DelegationRefused {
			t.Errorf("audit = %+v", a)
		}
	})
	t.Run("delegation-caller-not-allowed", func(t *testing.T) {
		s := contractVector(t, "delegation-caller-not-allowed")[0]
		run("delegation-caller-not-allowed", 0, service(s), func(e *provisioningEnv) {
			e.policy(teamRule, `{"repo": "*", "principals": ["service-other"], "capabilities": ["*"]}`)
		})
	})
	t.Run("delegation-cross-team-project", func(t *testing.T) {
		e, _ := run("delegation-cross-team-project", 0, "service-flow", nil)
		if e.refreshes != 0 {
			t.Errorf("%d refreshes for a known project", e.refreshes)
		}
	})
	t.Run("delegation-stale-permission", func(t *testing.T) {
		steps := contractVector(t, "delegation-stale-permission")
		e := newProvisioningEnv(t)
		if w := e.preview("service-flow", vectorAsPreview(t, steps[0])); w.Code != http.StatusOK {
			t.Fatalf("first call = %d %s", w.Code, w.Body)
		}
		if a := e.audits(); len(a) != 1 || a[0].CallerID != "service-flow" || a[0].ActorSubject != "person-1" ||
			a[0].ActorKind != domain.PrincipalUser || a[0].Result != domain.DelegationAllowed {
			t.Errorf("audit = %+v", a)
		}
		left := hiveTeam("team-a", 9, 2, "prj-1")
		left.Members = left.Members[1:]
		e.setTeams(left, e.teams[1])
		w := e.preview("service-flow", vectorAsPreview(t, steps[2]))
		wantRefusal(t, w, steps[2].Expect.HTTPStatus, steps[2].want(t).GetCode())
	})
	t.Run("team-missing-in-directory", func(t *testing.T) {
		steps := contractVector(t, "team-missing-in-directory")
		e := newProvisioningEnv(t, teamRule, delegationRule("service-flow", "tm_7"))
		e.setTeams(e.teams[1])
		body := vectorAsPreview(t, steps[0])
		w := e.preview("service-flow", body)
		wantRefusal(t, w, steps[0].Expect.HTTPStatus, steps[0].want(t).GetCode())
		if e.refreshes != 1 {
			t.Errorf("%d refreshes, want 1", e.refreshes)
		}
		// Hive has it now, and Combine learns it in the call.
		e.next = []domain.Team{hiveTeam("tm_7", 1, 0, "prj-1"), e.teams[0]}
		if w := e.preview("service-flow", body); w.Code != http.StatusOK || e.refreshes != 2 {
			t.Errorf("after the refresh = %d %s, %d refreshes", w.Code, w.Body, e.refreshes)
		}
	})
	t.Run("preview-context-on-mutation", func(t *testing.T) {
		s := contractVector(t, "preview-context-on-mutation")[0]
		var req combinev1.ProvisionRepoRequest
		if err := wire.Unmarshal(s.Request, &req); err != nil {
			t.Fatal(err)
		}
		e := newProvisioningEnv(t)
		if err := e.create("service-flow", &req); err == nil || err.Code != s.want(t).GetCode() || provisioningStatus[err.Code] != s.Expect.HTTPStatus {
			t.Errorf("a preview context for a change: %v", err)
		}
		// Nor does a preview take the context of a change.
		w := e.preview("service-flow", `{"context": {"actor_issuer": "`+vectorIssuer+`", "actor_subject": "person-1", "team_id": "team-a", "plan_id": "p", "run_id": "r", "step_id": "s"}, "name": "orbit"}`)
		wantRefusal(t, w, 400, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT)
		if a := e.audits(); len(a) != 0 {
			t.Errorf("audit = %+v", a)
		}
	})
}

// The digests of the vectors stand for whatever Combine answers.
func TestRepoAudienceContractVectors(t *testing.T) {
	for _, id := range []string{"repo-audience-digest", "repo-audience-members-refused"} {
		t.Run(id, func(t *testing.T) {
			e := newProvisioningEnv(t)
			digests := map[string]string{"aud-1": e.previewed(nil).GetAudience().GetDigest()}
			ran := 0
			for i, s := range contractVector(t, id) {
				if i == 1 && id == "repo-audience-digest" {
					e.setTeams(hiveTeam("team-a", 10, 2, "prj-1"), e.teams[1])
				}
				switch s.Route {
				case "POST /api/v1/provisioning/preview":
					ran++
					w := e.preview(s.Caller, string(s.Request))
					var got, want combinev1.PreviewRepoProvisioningResponse
					if err := wire.Unmarshal(w.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if err := wire.Unmarshal(s.Expect.Response, &want); err != nil {
						t.Fatal(err)
					}
					if a := want.GetAudience(); a != nil {
						if digests[a.GetDigest()] == "" {
							digests[a.GetDigest()] = got.GetAudience().GetDigest()
						}
						a.Digest = digests[a.GetDigest()]
					}
					if w.Code != s.Expect.HTTPStatus || !proto.Equal(&got, &want) {
						t.Errorf("step %d = %d %s, want %d %s", i, w.Code, w.Body, s.Expect.HTTPStatus, s.Expect.Response)
					}
				case "POST /api/v1/provisioning/repos":
					ran++
					var req combinev1.ProvisionRepoRequest
					if err := wire.Unmarshal(s.Request, &req); err != nil {
						t.Fatal(err)
					}
					req.ExpectedAudienceDigest = digests[req.GetExpectedAudienceDigest()]
					w := e.post("/provisioning/repos", &req)
					if w.Code != s.Expect.HTTPStatus {
						t.Errorf("step %d = %d %s, want %d", i, w.Code, w.Body, s.Expect.HTTPStatus)
					}
					if s.Expect.HTTPStatus == http.StatusCreated {
						continue // the last step
					}
					wantRefusal(t, w, s.Expect.HTTPStatus, s.want(t).GetCode())
				}
				e.nothingCreated()
			}
			if want := map[string]int{"repo-audience-digest": 4, "repo-audience-members-refused": 2}[id]; ran != want {
				t.Errorf("ran %d steps, want %d", ran, want)
			}
			if len(digests) == 2 && digests["aud-1"] == digests["aud-2"] {
				t.Error("the digest didn't change with the team")
			}
		})
	}
}

func TestPreviewProvisioning(t *testing.T) {
	type req = combinev1.PreviewRepoProvisioningRequest
	for name, c := range map[string]struct {
		change   func(*req)
		blocked  string
		audience bool
	}{
		"new project":    {func(r *req) { r.ProjectId = "" }, "", true},
		"bad name":       {func(r *req) { r.Name = "../.." }, "name_invalid@name", false},
		"public":         {func(r *req) { r.RequestedAudience = commonv1.AudienceScope_AUDIENCE_SCOPE_PUBLIC }, "audience_unsupported@requested_audience", false},
		"fort":           {func(r *req) { r.RequestedAudience = commonv1.AudienceScope_AUDIENCE_SCOPE_FORT }, "audience_unsupported@requested_audience", false},
		"no audience":    {func(r *req) { r.RequestedAudience = 0 }, "audience_required@requested_audience", false},
		"other audience": {func(r *req) { r.RequestedAudience = 99 }, "audience_required@requested_audience", false},
		"merge policy":   {func(r *req) { r.MergePolicy = 0 }, "merge_policy_required@merge_policy", true},
		"public URL": {func(r *req) {
			r.Source = &combinev1.PreviewRepoProvisioningRequest_PublicUrl{PublicUrl: "https://git.example.test/a"}
		}, "source_unsupported@public_url", true},
		"import":         {func(r *req) { r.Source = &combinev1.PreviewRepoProvisioningRequest_ImportRef{ImportRef: "imp-1"} }, "source_unsupported@import_ref", true},
		"grant":          {func(r *req) { r.ForgeGrantId = "g-1" }, "forge_grant_unusable@forge_grant_id", true},
		"planned person": {func(r *req) { r.PlannedAgentIds = []string{"person-2"} }, "invalid_agent@planned_agent_ids", false},
	} {
		t.Run(name, func(t *testing.T) {
			resp := newProvisioningEnv(t).previewed(c.change)
			if got := blockedCodes(resp); got != c.blocked || (resp.GetAudience() != nil) != c.audience {
				t.Errorf("blocked = %q, audience %v; want %q, %t", got, resp.GetAudience(), c.blocked, c.audience)
			}
		})
	}

	t.Run("taken name", func(t *testing.T) {
		e := newProvisioningEnv(t)
		if err := e.st.CreateRepo(t.Context(), &domain.Repo{Name: "orbit"}); err != nil {
			t.Fatal(err)
		}
		body, _ := wire.Marshal(previewRequest())
		if w := e.preview("service-flow", string(body)); w.Code != 200 || !strings.Contains(w.Body.String(), "name_taken") {
			t.Errorf("answer = %d %s", w.Code, w.Body)
		}
	})
	t.Run("member without the right to create", func(t *testing.T) {
		e := newProvisioningEnv(t, `{"principals": ["*"], "grants": [{"permission": "combine:repo:read", "scope": {"repo": "self"}}]}`, delegationRule("service-flow", "team-a"))
		if got := blockedCodes(e.previewed(nil)); got != "missing_right@" {
			t.Errorf("blocked = %q", got)
		}
	})
	t.Run("not a member", func(t *testing.T) {
		e := newProvisioningEnv(t, teamRule, delegationRule("service-flow", "team-b"))
		body := strings.NewReplacer("person-1", "person-2", "team-a", "team-b", "prj-1", "prj-of-team-b").Replace
		raw, _ := wire.Marshal(previewRequest())
		wantRefusal(t, e.preview("service-flow", body(string(raw))), 403, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED)
	})
	t.Run("no policy", func(t *testing.T) {
		st := openTestStore(t)
		ctx, ha := newPolicyContext(t, config.DefaultConfig(), st, policy.Bootstrap{HiveTeams: true}, backend.BackendConfig{}, log.New(io.Discard))
		for name, gate := range map[string]*delegation.Gate{
			"gate": delegation.NewGate(delegation.Config{Policies: testports.People(policy.ProviderFromContext(ctx), st), Store: st, Issuer: vectorIssuer}), "no gate": nil,
		} {
			e := &provisioningEnv{t: t, st: st, router: NewRouter(delegation.WithContext(ctx, gate), ha)}
			e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"))
			raw, _ := wire.Marshal(previewRequest())
			w := e.preview("service-flow", string(raw))
			t.Log(name)
			wantRefusal(t, w, 403, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED)
		}
	})
	t.Run("too many planned agents", func(t *testing.T) {
		e := newProvisioningEnv(t)
		r := previewRequest()
		for i := range 1001 {
			r.PlannedAgentIds = append(r.PlannedAgentIds, fmt.Sprint("a-", i))
		}
		raw, _ := wire.Marshal(r)
		wantRefusal(t, e.preview("service-flow", string(raw)), 422, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_LIMIT_EXCEEDED)
	})
	t.Run("not JSON", func(t *testing.T) {
		wantRefusal(t, newProvisioningEnv(t).preview("service-flow", "{"), 400, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT)
	})
}

// The audience is what the rules give, not who is in the team.
func TestPreviewAudience(t *testing.T) {
	flow := delegationRule("service-flow", "team-a")
	digest := func(resp *combinev1.PreviewRepoProvisioningResponse) string { return resp.GetAudience().GetDigest() }

	t.Run("administrators count", func(t *testing.T) {
		e := newProvisioningEnv(t, teamRule, flow, `{"repo": "*", "principals": ["admin-1", "person-2"], "capabilities": ["repo:admin"]}`)
		a := e.previewed(nil).GetAudience()
		if a.GetHumanCount()+a.GetAgentCount() != 12 || !strings.Contains(a.GetSummary(), "administrators") {
			t.Errorf("audience = %v", a)
		}
	})
	t.Run("everyone may read", func(t *testing.T) {
		e := newProvisioningEnv(t, teamRule, flow, `{"repo": "or*", "principals": ["*"], "capabilities": ["repo:read"]}`)
		if resp := e.previewed(nil); blockedCodes(resp) != "isolation_unsupported@requested_audience" || resp.GetAudience() != nil {
			t.Errorf("answer = %v", resp)
		}
		fort := e.previewed(func(r *combinev1.PreviewRepoProvisioningRequest) {
			r.RequestedAudience = commonv1.AudienceScope_AUDIENCE_SCOPE_FORT
		})
		if blockedCodes(fort) != "" || fort.GetAudience().GetScope() != commonv1.AudienceScope_AUDIENCE_SCOPE_FORT {
			t.Errorf("fort = %v", fort)
		}
	})
	t.Run("Leads may merge", func(t *testing.T) {
		e := newProvisioningEnv(t, teamRule, flow, `{"id": "project-lead-access", "principals": ["*"], "grants": [
			{"permission": "combine:pr:merge", "scope": {"repo": "self:lead"}}]}`)
		a := e.previewed(nil)
		if blockedCodes(a) != "" || a.GetAudience().GetHumanCount() != 9 || a.GetAudience().GetAgentCount() != 2 {
			t.Errorf("answer = %v", a)
		}
	})
	t.Run("the team can't read", func(t *testing.T) {
		e := newProvisioningEnv(t, `{"principals": ["*"], "grants": [{"permission": "combine:repo:create", "scope": {"repo": "self"}}]}`, flow)
		if resp := e.previewed(nil); blockedCodes(resp) != "audience_unsupported@requested_audience" {
			t.Errorf("answer = %v", resp)
		}
	})
	t.Run("planned agents", func(t *testing.T) {
		e := newProvisioningEnv(t)
		now := digest(e.previewed(nil))
		planned := e.previewed(func(r *combinev1.PreviewRepoProvisioningRequest) {
			r.PlannedAgentIds = []string{"agent-3", "agent-2", "agent-3"}
		})
		if digest(planned) == now || planned.GetAudience().GetAgentCount() != 3 {
			t.Errorf("planned = %v", planned.GetAudience())
		}
		// They have no rights from it.
		if digest(e.previewed(nil)) != now {
			t.Error("a preview changed the audience")
		}
		e.setTeams(hiveTeam("team-a", 9, 3, "prj-1"), e.teams[1])
		if got := digest(e.previewed(nil)); got != digest(planned) {
			t.Error("the digest differs once the planned agents are in the team")
		}
	})
	t.Run("only access changes the digest", func(t *testing.T) {
		e := newProvisioningEnv(t)
		first := digest(e.previewed(nil))
		e.policy(`{"repo": "elsewhere", "principals": ["someone"], "capabilities": ["repo:read"]}`, teamRule, flow)
		if digest(e.previewed(nil)) != first {
			t.Error("an unrelated rule changed the digest")
		}
		e.policy(teamRule, flow, `{"repo": "orbit", "principals": ["someone"], "capabilities": ["repo:read"]}`)
		if digest(e.previewed(nil)) == first {
			t.Error("a new reader didn't change the digest")
		}
		e.policy(teamRule, flow, `{"repo": "orbit", "principals": ["person-2"], "capabilities": ["repo:write"]}`)
		if digest(e.previewed(nil)) == first {
			t.Error("more rights didn't change the digest")
		}
	})
}

// Every write works the audience and the rights out again.
func TestConfirmAudience(t *testing.T) {
	flow := delegationRule("service-flow", "team-a")
	setUp := func(t *testing.T) (*provisioningEnv, *combinev1.ProvisionRepoRequest) {
		e := newProvisioningEnv(t)
		return e, &combinev1.ProvisionRepoRequest{
			Context: &commonv1.DelegatedExecutionContext{ActorIssuer: vectorIssuer, ActorSubject: "person-1", TeamId: "team-a", PlanId: "p", RunId: "r", StepId: "s"},
			Repo:    &combinev1.CreateRepoRequest{Name: "orbit"}, ProjectId: "prj-1",
			RequestedAudience: commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM, ExpectedAudienceDigest: e.previewed(nil).GetAudience().GetDigest(),
		}
	}
	for name, c := range map[string]struct {
		change func(*provisioningEnv, *combinev1.ProvisionRepoRequest)
		want   commonv1.ProvisioningErrorCode // 0 for allowed
	}{
		"unchanged": {func(*provisioningEnv, *combinev1.ProvisionRepoRequest) {}, 0},
		"new reader": {func(e *provisioningEnv, _ *combinev1.ProvisionRepoRequest) {
			e.policy(teamRule, flow, `{"repo": "*", "principals": ["someone"], "capabilities": ["repo:read"]}`)
		}, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED},
		"broad rule": {func(e *provisioningEnv, _ *combinev1.ProvisionRepoRequest) {
			e.policy(teamRule, flow, `{"repo": "*", "principals": ["*"], "capabilities": ["repo:read"]}`)
		}, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED},
		"caller lost its right": {
			func(e *provisioningEnv, _ *combinev1.ProvisionRepoRequest) { e.policy(teamRule) },
			commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED,
		},
		"no digest": {
			func(_ *provisioningEnv, r *combinev1.ProvisionRepoRequest) { r.ExpectedAudienceDigest = "" },
			commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED,
		},
		"no scope": {
			func(_ *provisioningEnv, r *combinev1.ProvisionRepoRequest) { r.RequestedAudience = 0 },
			commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED,
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, req := setUp(t)
			c.change(e, req)
			var got commonv1.ProvisioningErrorCode
			if err := e.create("service-flow", req); err != nil {
				got = err.Code
			}
			if got != c.want {
				t.Errorf("code = %s, want %s", got, c.want)
			}
		})
	}

	t.Run("a refresh finds the confirmed agent", func(t *testing.T) {
		e, req := setUp(t)
		req.ExpectedAudienceDigest = e.previewed(func(r *combinev1.PreviewRepoProvisioningRequest) { r.PlannedAgentIds = []string{"agent-3"} }).GetAudience().GetDigest()
		e.next = []domain.Team{hiveTeam("team-a", 9, 3, "prj-1"), e.teams[1]}
		if err := e.create("service-flow", req); err != nil || e.refreshes != 1 {
			t.Errorf("err = %v after %d refreshes", err, e.refreshes)
		}
		req.ExpectedAudienceDigest = "sha256:other"
		if err := e.create("service-flow", req); err == nil || e.refreshes != 2 {
			t.Errorf("err = %v after %d refreshes", err, e.refreshes)
		}
	})
}
