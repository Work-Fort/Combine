package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credfile"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/tests/gitsource"
)

const (
	// personToken is the token in the vectors.
	personToken = "example-not-a-token"

	codeConsent = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING

	grantPending = combinev1.ForgeGrantState_FORGE_GRANT_STATE_PENDING
	grantActive  = combinev1.ForgeGrantState_FORGE_GRANT_STATE_ACTIVE
	grantRevoked = combinev1.ForgeGrantState_FORGE_GRANT_STATE_REVOKED
	grantInvalid = combinev1.ForgeGrantState_FORGE_GRANT_STATE_INVALIDATED

	actSync   = combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_SYNC
	actPush   = combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_PUSH_BRANCH
	actMerge  = combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_MERGE
	actCreate = combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_CREATE_REPOSITORY
)

// grantWorld is what a server with grants has besides a provisioningEnv.
type grantWorld struct {
	forge  *fake.Forge
	creds  *credentials.Service
	people *grants.Service
	be     *backend.Backend
	origin string
	leads  *testLeads
	logs   *syncBuffer
	later  atomic.Int64
	// gitTokens are the tokens that git ran with, and beforeGit runs before each call.
	gitTokens []string
	beforeGit func(ctx context.Context, args []string)
	ca        string
	// remote, if set, is the bare repository that every URL stands for, and remotes
	// those of some OWNER/REPO.
	remote  string
	remotes map[string]string
	env     *provisioningEnv
}

type testLeads struct {
	leads domain.ProjectLeads
	err   error
}

func (l *testLeads) CurrentProjectLeads(context.Context) (domain.ProjectLeads, error) {
	return l.leads, l.err
}

// leadsOfPrj1 makes agent-1 a Lead.
func leadsOfPrj1() domain.ProjectLeads {
	team := hiveTeam("team-a", 9, 2, "prj-1")
	team.Projects[0].LeadAgentIDs = []string{"agent-1"}
	return domain.NewProjectLeads([]domain.Team{team})
}

// RunPublic is RunWithToken without a token.
func (g *grantWorld) RunPublic(ctx context.Context, origin, repository string, call domain.ForgeGitCall) (string, error) {
	return g.RunWithToken(ctx, origin, repository, domain.ForgeToken{}, call)
}

// RunWithToken runs git in the repository, for the test server.
func (g *grantWorld) RunWithToken(ctx context.Context, origin, repository string, token domain.ForgeToken, call domain.ForgeGitCall) (string, error) {
	args := call.Args(origin + "/" + repository + ".git")
	g.gitTokens = append(g.gitTokens, token.Reveal())
	if g.beforeGit != nil {
		g.beforeGit(ctx, args)
	}
	if g.remote != "" {
		args = call.Args(g.remote)
	}
	if dir := g.remotes[repository]; dir != "" {
		args = call.Args(dir)
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", g.env.path(call.Repo)}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_SSL_CAINFO="+g.ca)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%w: %s%s", err, out, stderr.String())
	}
	return string(out), err
}

func newGrantWorld(t *testing.T, origin string) *grantWorld {
	return &grantWorld{
		origin: origin, leads: &testLeads{}, logs: &syncBuffer{},
		forge: fake.New(fake.WithAccounts(map[string]domain.ForgeAccount{personToken: {ID: "acct-1", Login: "person-one"}})),
	}
}

func (g *grantWorld) connect(t *testing.T) func(context.Context, *provisioningEnv, *provisioning.Config) context.Context {
	return func(ctx context.Context, e *provisioningEnv, pc *provisioning.Config) context.Context {
		ctx = log.WithContext(ctx, log.NewWithOptions(g.logs, log.Options{Level: log.DebugLevel}))
		g.env, g.be = e, backend.FromContext(ctx)
		keys := t.TempDir()
		g.creds = credentials.Start(ctx, credentials.Options{
			Store: e.st, Files: credfile.Files{KeyFile: keys + "/key", MarkFile: keys + "/mark", DataPath: e.dir}, Local: true,
			Providers: map[string]credentials.Provider{"github": {Origin: g.origin, User: "x-access-token"}},
			Logger:    log.New(g.logs),
		})
		if p := g.creds.Problem(); p != "" {
			t.Fatal(p)
		}
		t.Cleanup(func() { _ = g.creds.Close() })
		g.people = grants.New(grants.Config{
			Store: e.st, Credentials: g.creds, Gate: e.gate, Leads: g.leads, Git: g, Issuer: vectorIssuer,
			Forge:   func(string) (domain.Forge, error) { return g.forge, nil },
			Public:  func(string) (domain.Forge, error) { return g.forge, nil },
			Origins: map[string]string{"github": g.origin},
			Now:     func() time.Time { return time.Now().Add(time.Duration(g.later.Load())) },
		})
		g.be.SetGrants(g.people)
		pc.Grants, pc.CheckSync = g.people, backend.ValidateUpstreamSync
		return grants.WithContext(ctx, g.people)
	}
}

type grantEnv struct {
	*provisioningEnv
	*grantWorld
}

func newGrantEnv(t *testing.T) *grantEnv {
	t.Helper()
	return newGrantEnvOn(t, openTestStore(t))
}

func newGrantEnvOn(t *testing.T, st domain.Store) *grantEnv {
	t.Helper()
	g := newGrantWorld(t, "https://git.example.test")
	e := &grantEnv{startProvisioningServer(t, st, t.TempDir(), nil, backend.BackendConfig{}, nil, nil, g.connect(t)), g}
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"), hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	t.Cleanup(func() { e.wantNoToken() })
	return e
}

// wantNoToken checks that the log and the database don't have the token.
func (g *grantWorld) wantNoToken() {
	g.env.t.Helper()
	if strings.Contains(g.logs.String(), personToken) {
		g.env.t.Error("the token is in the log")
	}
}

// answer checks that no answer has the token.
func (g *grantWorld) answer(w *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	g.env.t.Helper()
	if strings.Contains(w.Body.String(), personToken) {
		g.env.t.Error("the token is in an answer")
	}
	return w
}

func newRepoGrant(actions ...combinev1.ForgeGrantAction) *combinev1.CreateForgeGrantRequest {
	return &combinev1.CreateForgeGrantRequest{
		IdempotencyKey: "k-grant", Token: personToken, TeamId: "team-a", UserEligibility: combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS,
		Target: &combinev1.CreateForgeGrantRequest_NewRepository{NewRepository: &combinev1.NewForgeRepository{
			ForgeUrl: "https://git.example.test", Namespace: "acme", Name: "orbit", Visibility: combinev1.RepoVisibility_REPO_VISIBILITY_PRIVATE,
		}},
		AllowedActions: append(actions, actCreate),
	}
}

func (g *grantWorld) give(req *combinev1.CreateForgeGrantRequest) *combinev1.ForgeGrant {
	g.env.t.Helper()
	return answered[combinev1.CreateForgeGrantResponse](g.env.t, g.answer(g.env.postAs("person-1", "/forge-grants", req)), 201).GetGrant()
}

func (g *grantWorld) stored(id string) *domain.ForgeGrant {
	g.env.t.Helper()
	got, err := g.env.st.LockForgeGrant(g.env.t.Context(), id)
	if err != nil {
		g.env.t.Fatal(err)
	}
	return got
}

// wantEnded checks that the grant is over and its token gone.
func (g *grantWorld) wantEnded(id string, state domain.ForgeGrantState) {
	g.env.t.Helper()
	got := g.stored(id)
	c, err := g.env.st.LockForgeCredential(g.env.t.Context(), got.Credential)
	if err != nil {
		g.env.t.Fatal(err)
	}
	if got.State != state || !got.Disposed || got.EndedReason == "" || got.EndedAt.IsZero() || c.State != domain.CredentialEnded || len(c.Secret.Ciphertext) != 0 {
		g.env.t.Errorf("grant = %+v, credential %s; want it %s and the token gone", got, c.State, state)
	}
}

func (e *grantEnv) upstreamRequest(id string) *combinev1.ProvisionRepoRequest {
	req := e.repoRequest()
	req.Repo.Upstream, req.ForgeGrantId = "acme/orbit", id
	return req
}

func (e *grantEnv) provision(req *combinev1.ProvisionRepoRequest) *httptest.ResponseRecorder {
	return e.answer(e.post("/provisioning/repos", req))
}

// subset reports where got lacks something of want, without the fields in skip.
func subset(path string, want, got any, skip map[string]string) string {
	switch w := want.(type) {
	case map[string]any:
		g, _ := got.(map[string]any)
		for k, v := range w {
			if _, ok := skip[k]; ok {
				continue
			}
			if diff := subset(path+"."+k, v, g[k], skip); diff != "" {
				return diff
			}
		}
	default:
		if fmt.Sprint(want) != fmt.Sprint(got) {
			return fmt.Sprintf("%s = %v, want %v", path, got, want)
		}
	}
	return ""
}

func wantVector(t *testing.T, s contractStep, w *httptest.ResponseRecorder, skip ...string) {
	t.Helper()
	var want, got map[string]any
	if err := errors.Join(json.Unmarshal(s.Expect.Response, &want), json.Unmarshal(w.Body.Bytes(), &got)); err != nil {
		t.Fatal(err, w.Body)
	}
	skipped := map[string]string{}
	for _, k := range skip {
		skipped[k] = ""
	}
	if diff := subset("", want, got, skipped); diff != "" || w.Code != s.Expect.HTTPStatus {
		t.Errorf("answer = %d %s: %s, want %d", w.Code, w.Body, diff, s.Expect.HTTPStatus)
	}
}

func TestForgeGrantContractVectors(t *testing.T) {
	provision := func(t *testing.T, e *grantEnv, s contractStep, id string) *httptest.ResponseRecorder {
		t.Helper()
		var req combinev1.ProvisionRepoRequest
		if err := wire.Unmarshal(s.Request, &req); err != nil {
			t.Fatal(err)
		}
		req.ForgeGrantId, req.ExpectedAudienceDigest = id, e.digest()
		return e.provision(&req)
	}
	t.Run("grant-new-repository", func(t *testing.T) {
		e, s := newGrantEnv(t), contractVector(t, "grant-new-repository")
		var req combinev1.CreateForgeGrantRequest
		if err := wire.Unmarshal(s[0].Request, &req); err != nil {
			t.Fatal(err)
		}
		w := e.answer(e.postAs("person-1", "/forge-grants", &req))
		wantVector(t, s[0], w, "grant_id", "pending_until")
		g := answered[combinev1.CreateForgeGrantResponse](t, w, 201).GetGrant()
		if left := time.Until(g.GetPendingUntil().AsTime()); left < 59*time.Minute || left > time.Hour {
			t.Errorf("pending for %s", left)
		}

		w = provision(t, e, s[1], g.GetGrantId())
		wantVector(t, s[1], w, "grant_id", "forge_repo_id", "repo_id", "id")
		resp := answered[combinev1.ProvisionRepoResponse](t, w, 201)
		if bound := resp.GetForgeGrant(); bound.GetGrantId() != g.GetGrantId() || bound.GetRepoId() != resp.GetRepo().GetId() || bound.GetTarget().GetForgeRepoId() == "" {
			t.Errorf("bound = %v", bound)
		}
		if r := resp.GetRetained(); len(r) != 1 || r[0].GetService() != "github" || r[0].GetName() != "acme/orbit" {
			t.Errorf("retained = %v", r)
		}
		if got := e.forge.Creators(); fmt.Sprint(got) != "["+personToken+"]" {
			t.Errorf("created with %v", got)
		}
		if made := e.forge.Created(); len(made) != 1 || !made[0].Private || made[0].Visibility != domain.ForgePrivate || made[0].OwnAccount {
			t.Errorf("created = %+v", made)
		}
		e.wantRepos("orbit")
		// Without SYNC nothing connects the two.
		if repo, err := e.st.GetRepoByName(t.Context(), "orbit"); err != nil || repo.UpstreamURL != "" || repo.UpstreamByGrant {
			t.Errorf("repository = %+v, %v", repo, err)
		}
		if again := answered[combinev1.ProvisionRepoResponse](t, provision(t, e, s[1], g.GetGrantId()), 201); !proto.Equal(again, resp) || len(e.forge.Created()) != 1 {
			t.Errorf("replay = %v", again)
		}
	})
	t.Run("grant-other-name", func(t *testing.T) {
		e, s := newGrantEnv(t), contractVector(t, "grant-other-name")
		wantVector(t, s[0], provision(t, e, s[0], e.give(newRepoGrant()).GetGrantId()), "message")
		e.wantRepos()
		if len(e.forge.Created()) != 0 {
			t.Error("something was created")
		}
	})
	t.Run("grant-pending-expired", func(t *testing.T) {
		e, s := newGrantEnv(t), contractVector(t, "grant-pending-expired")
		id := e.give(newRepoGrant()).GetGrantId()
		e.later.Store(int64(time.Hour + time.Second))
		wantVector(t, s[1], provision(t, e, s[1], id), "message")
		e.wantRepos()
		if len(e.forge.Created()) != 0 {
			t.Error("something was created")
		}
		e.wantEnded(id, domain.GrantInvalidated)
	})
}

func TestCreateForgeGrant(t *testing.T) {
	t.Run("who", func(t *testing.T) {
		e := newGrantEnv(t)
		for user, status := range map[string]int{"service-flow": 403, "robot": 403, "root": 403, "nobody": 401} {
			if w := e.answer(e.postAs(user, "/forge-grants", newRepoGrant())); w.Code != status {
				t.Errorf("%s: %d %s", user, w.Code, w.Body)
			}
		}
		req := newRepoGrant()
		req.TeamId = "team-b"
		wantRefusal(t, e.postAs("person-2", "/forge-grants", req), 403, codeDenied)
		req.TeamId = "team-c"
		wantRefusal(t, e.postAs("person-1", "/forge-grants", req), 403, codeDenied)
		req = newRepoGrant()
		req.ProjectId = "prj-of-team-b"
		wantRefusal(t, e.postAs("person-1", "/forge-grants", req), 403, codeDenied)
	})
	t.Run("what", func(t *testing.T) {
		e := newGrantEnv(t)
		target := func(req *combinev1.CreateForgeGrantRequest) *combinev1.NewForgeRepository {
			return req.GetNewRepository()
		}
		existing := func(url string) func(*combinev1.CreateForgeGrantRequest) {
			return func(r *combinev1.CreateForgeGrantRequest) {
				r.Target = &combinev1.CreateForgeGrantRequest_RepositoryUrl{RepositoryUrl: url}
				r.AllowedActions = []combinev1.ForgeGrantAction{actSync}
			}
		}
		for name, c := range map[string]struct {
			change func(*combinev1.CreateForgeGrantRequest)
			status int
			code   commonv1.ProvisioningErrorCode
		}{
			"no key":             {func(r *combinev1.CreateForgeGrantRequest) { r.IdempotencyKey = "" }, 400, codeInvalid},
			"no token":           {func(r *combinev1.CreateForgeGrantRequest) { r.Token = "" }, 400, codeInvalid},
			"a line in a token":  {func(r *combinev1.CreateForgeGrantRequest) { r.Token += "\nx" }, 400, codeInvalid},
			"wrong token":        {func(r *combinev1.CreateForgeGrantRequest) { r.Token = "other" }, 403, codeConsent},
			"no target":          {func(r *combinev1.CreateForgeGrantRequest) { r.Target = nil }, 400, codeInvalid},
			"no actions":         {func(r *combinev1.CreateForgeGrantRequest) { r.AllowedActions = nil }, 400, codeInvalid},
			"an unknown action":  {func(r *combinev1.CreateForgeGrantRequest) { r.AllowedActions = append(r.AllowedActions, 77) }, 400, codeInvalid},
			"an action twice":    {func(r *combinev1.CreateForgeGrantRequest) { r.AllowedActions = append(r.AllowedActions, actCreate) }, 400, codeInvalid},
			"not creating it":    {func(r *combinev1.CreateForgeGrantRequest) { r.AllowedActions[0] = actPush }, 400, codeInvalid},
			"no eligibility":     {func(r *combinev1.CreateForgeGrantRequest) { r.UserEligibility = 0 }, 400, codeInvalid},
			"no visibility":      {func(r *combinev1.CreateForgeGrantRequest) { target(r).Visibility = 0 }, 400, codeInvalid},
			"another forge":      {func(r *combinev1.CreateForgeGrantRequest) { target(r).ForgeUrl = "https://evil.example.test" }, 400, codeInvalid},
			"another port":       {func(r *combinev1.CreateForgeGrantRequest) { target(r).ForgeUrl = "https://git.example.test:8443" }, 400, codeInvalid},
			"not HTTPS":          {func(r *combinev1.CreateForgeGrantRequest) { target(r).ForgeUrl = "http://git.example.test" }, 400, codeInvalid},
			"a path in the name": {func(r *combinev1.CreateForgeGrantRequest) { target(r).Name = "a/b" }, 400, codeInvalid},
			"credentials in it":  {existing("https://u:p@git.example.test/acme/app"), 400, codeInvalid},
			"missing repository": {existing("https://git.example.test/acme/app"), 403, codeConsent},
			"a fork of nothing": {func(r *combinev1.CreateForgeGrantRequest) {
				r.Target = &combinev1.CreateForgeGrantRequest_Fork{Fork: &combinev1.ForkForgeTarget{}}
			}, 400, codeInvalid},
			"a repository without a project": {func(r *combinev1.CreateForgeGrantRequest) { r.RepoId = "1" }, 400, codeInvalid},
		} {
			req := newRepoGrant()
			c.change(req)
			t.Run(name, func(t *testing.T) {
				wantRefusal(t, e.answer(e.postAs("person-1", "/forge-grants", req)), c.status, c.code)
			})
		}
		if list, err := e.st.ListOpenForgeGrants(t.Context()); err != nil || len(list) != 0 {
			t.Errorf("grants = %v, %v", list, err)
		}
	})
	t.Run("a push needs the right to push", func(t *testing.T) {
		e := newGrantEnv(t)
		ref := domain.ForgeRepoRef{Host: "git.example.test", Owner: "acme", Name: "app"}
		e.forge.Put(ref, domain.ForgeRepoSettings{}, nil)
		e.forge.Change(ref, func(r *domain.ForgeRepoInfo) { r.CanPush = false })
		req := newRepoGrant()
		req.Target = &combinev1.CreateForgeGrantRequest_RepositoryUrl{RepositoryUrl: "https://git.example.test/acme/app"}
		req.AllowedActions = []combinev1.ForgeGrantAction{actSync, actPush}
		wantRefusal(t, e.postAs("person-1", "/forge-grants", req), 403, codeConsent)
		req.AllowedActions = req.AllowedActions[:1]
		if g := e.give(req); g.GetTarget().GetForgeRepoId() == "" || len(g.GetAllowedActions()) != 1 {
			t.Errorf("grant = %v", g)
		}
	})
	t.Run("replay, list and revoke", func(t *testing.T) {
		e := newGrantEnv(t)
		first := e.give(newRepoGrant())
		req := newRepoGrant()
		req.Token = "another"
		if again := e.give(req); !proto.Equal(first, again) {
			t.Errorf("replay = %v, want %v", again, first)
		}
		req.UserEligibility = combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_OWNER_ONLY
		wantRefusal(t, e.postAs("person-1", "/forge-grants", req), 409, codeConflict)

		list := func(user string) *httptest.ResponseRecorder {
			r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/forge-grants", nil)
			r.Header.Set("Authorization", "Bearer "+user)
			w := httptest.NewRecorder()
			e.router.ServeHTTP(w, r)
			return e.answer(w)
		}
		if got := answered[combinev1.ListForgeGrantsResponse](t, list("person-1"), 200).GetGrants(); len(got) != 1 || !proto.Equal(got[0], first) {
			t.Errorf("list = %v", got)
		}
		if got := answered[combinev1.ListForgeGrantsResponse](t, list("person-2"), 200).GetGrants(); len(got) != 0 {
			t.Errorf("somebody else sees %v", got)
		}
		wantRefusal(t, list("service-flow"), 403, codeDenied)

		path, end := "/forge-grants/"+first.GetGrantId()+"/revoke", &combinev1.RevokeForgeGrantRequest{IdempotencyKey: "k-end", Reason: "Done"}
		wantRefusal(t, e.postAs("person-2", path, end), 403, codeDenied)
		wantRefusal(t, e.postAs("service-flow", path, end), 403, codeDenied)
		// Also after they left the team.
		e.setTeams(domain.Team{ID: "team-a", Slug: "team-a"})
		for range 2 {
			got := answered[combinev1.RevokeForgeGrantResponse](t, e.postAs("person-1", path, end), 200).GetGrant()
			if got.GetState() != grantRevoked || got.GetEndedReason() != "Done" || got.GetRevision() != 2 || got.GetEndedAt() == nil || got.GetPendingUntil() != nil {
				t.Errorf("revoked = %v", got)
			}
		}
		e.wantEnded(first.GetGrantId(), domain.GrantRevoked)
	})
}

func TestProvisionUpstream(t *testing.T) {
	t.Run("only the right grant", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant()).GetGrantId()
		for name, c := range map[string]struct {
			change func(*combinev1.ProvisionRepoRequest)
			status int
			code   commonv1.ProvisioningErrorCode
		}{
			"no grant":     {func(r *combinev1.ProvisionRepoRequest) { r.ForgeGrantId = "" }, 403, codeConsent},
			"no upstream":  {func(r *combinev1.ProvisionRepoRequest) { r.Repo.Upstream = "" }, 400, codeInvalid},
			"unknown":      {func(r *combinev1.ProvisionRepoRequest) { r.ForgeGrantId = "x" }, 403, codeConsent},
			"other person": {func(r *combinev1.ProvisionRepoRequest) { r.Context.ActorSubject = "person-2" }, 403, codeConsent},
			"other host":   {func(r *combinev1.ProvisionRepoRequest) { r.Repo.Upstream = "https://evil.example.test/acme/orbit" }, 403, codeConsent},
			"events":       {func(r *combinev1.ProvisionRepoRequest) { r.Repo.UpstreamEvents = true }, 400, codeInvalid},
			"no sync":      {func(r *combinev1.ProvisionRepoRequest) { r.Repo.SyncMode = "auto" }, 403, codeConsent},
			"trunk":        {func(r *combinev1.ProvisionRepoRequest) { r.Repo.AllowTrunkPush = true }, 403, codePolicy},
		} {
			req := e.upstreamRequest(id)
			c.change(req)
			t.Run(name, func(t *testing.T) { wantRefusal(t, e.provision(req), c.status, c.code) })
		}
		e.wantRepos()
		if len(e.forge.Created()) != 0 || e.stored(id).State != domain.GrantPending {
			t.Error("something was created")
		}
	})
	t.Run("name taken on the forge", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant()).GetGrantId()
		e.forge.Put(domain.ForgeRepoRef{Host: "git.example.test", Owner: "acme", Name: "orbit"}, domain.ForgeRepoSettings{}, nil)
		wantRefusal(t, e.provision(e.upstreamRequest(id)), 409, codeNameTaken)
		e.wantRepos()
		if g := e.stored(id); g.ForgeRepoID != "" || g.Operation != "" || len(e.forge.Created()) != 0 {
			t.Errorf("grant = %+v", g)
		}
	})
	t.Run("the answer is lost, and it was created", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant()).GetGrantId()
		e.forge.OnCreate(func(create func()) error { create(); return errors.New("connection reset") })
		resp := answered[combinev1.ProvisionRepoResponse](t, e.provision(e.upstreamRequest(id)), 201)
		if resp.GetForgeGrant().GetState() != grantActive || len(e.forge.Created()) != 1 {
			t.Errorf("answer = %v", resp)
		}
		e.wantRepos("orbit")
	})
	t.Run("the answer is lost, and it shows up later", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant()).GetGrantId()
		var late func()
		asked := 0
		e.forge.OnCreate(func(create func()) error { asked++; late = create; return errors.New("connection reset") })
		for range 2 {
			w := e.provision(e.upstreamRequest(id))
			wantRefusal(t, w, 409, codeUnknown)
			var refused commonv1.ProvisioningError
			if err := wire.Unmarshal(w.Body.Bytes(), &refused); err != nil || refused.GetOperationId() == "" {
				t.Errorf("no operation: %s", w.Body)
			}
		}
		other := e.upstreamRequest(id)
		other.IdempotencyKey = "k-other"
		wantRefusal(t, e.provision(other), 409, codeInProgress)
		e.wantRepos()
		late()
		resp := answered[combinev1.ProvisionRepoResponse](t, e.provision(e.upstreamRequest(id)), 201)
		if resp.GetForgeGrant().GetState() != grantActive || asked != 1 {
			t.Errorf("asked %d times: %v", asked, resp)
		}
		e.wantRepos("orbit")
	})
	t.Run("the answer is lost for good", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant()).GetGrantId()
		e.forge.OnCreate(func(func()) error { return errors.New("connection reset") })
		wantRefusal(t, e.provision(e.upstreamRequest(id)), 409, codeUnknown)
		e.later.Store(int64(11 * time.Minute))
		wantRefusal(t, e.provision(e.upstreamRequest(id)), 403, codeConsent)
		e.wantEnded(id, domain.GrantInvalidated)
		e.wantRepos()
	})
	t.Run("refused by the forge", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant()).GetGrantId()
		e.forge.OnCreate(func(func()) error { return &domain.ForgePermissionError{Permission: "administration: write"} })
		wantRefusal(t, e.provision(e.upstreamRequest(id)), 403, codeConsent)
		e.forge.OnCreate(nil)
		answered[combinev1.ProvisionRepoResponse](t, e.provision(e.upstreamRequest(id)), 201)
	})
	t.Run("the name here was taken meanwhile", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant(actSync)).GetGrantId()
		e.forge.OnCreate(func(create func()) error {
			create()
			return e.st.CreateRepo(t.Context(), &domain.Repo{Name: "orbit"})
		})
		w := e.provision(e.upstreamRequest(id))
		wantRefusal(t, w, 409, codeNameTaken)
		if !strings.Contains(w.Body.String(), "acme/orbit was created on the forge and stays there") {
			t.Errorf("the left over repository isn't reported: %s", w.Body)
		}
		// The same access is good for another try, under another name.
		req := e.upstreamRequest(id)
		req.Repo.Name, req.IdempotencyKey = "orbit-2", "k-2"
		resp := answered[combinev1.ProvisionRepoResponse](t, e.provision(req), 201)
		if len(e.forge.Created()) != 1 || resp.GetForgeGrant().GetState() != grantActive {
			t.Errorf("answer = %v", resp)
		}
		repo, err := e.st.GetRepoByName(t.Context(), "orbit-2")
		if err != nil || !repo.UpstreamByGrant || repo.UpstreamURL != "https://git.example.test/acme/orbit.git" || repo.UpstreamSyncMode != domain.UpstreamSyncAuto {
			t.Errorf("repository = %+v, %v", repo, err)
		}
	})
	t.Run("cleanup keeps the one on the forge", func(t *testing.T) {
		e := newGrantEnv(t)
		id := e.give(newRepoGrant()).GetGrantId()
		made := answered[combinev1.ProvisionRepoResponse](t, e.provision(e.upstreamRequest(id)), 201)
		gone := answered[combinev1.ConditionalDeleteRepoResponse](t, e.deleteRepo(deleteRequest(made.GetRepo().GetId())), 200)
		if r := gone.GetRetained(); len(r) != 1 || r[0].GetService() != "github" || r[0].GetName() != "acme/orbit" || r[0].GetId() == "" {
			t.Errorf("retained = %v", r)
		}
		e.wantRepos()
		e.wantEnded(id, domain.GrantInvalidated)
	})
}

func TestPreviewForgeGrant(t *testing.T) {
	e := newGrantEnv(t)
	g := e.give(newRepoGrant(actPush))
	preview := func(id string) *combinev1.PreviewRepoProvisioningResponse {
		return e.previewed(func(r *combinev1.PreviewRepoProvisioningRequest) { r.ForgeGrantId = id })
	}
	if got := preview(g.GetGrantId()); blockedCodes(got) != "" || !proto.Equal(got.GetForgeGrant(), g) || !got.GetCanPublish() {
		t.Errorf("preview = %v", got)
	}
	if got := preview("x"); blockedCodes(got) != "forge_grant_unusable@forge_grant_id" || got.GetForgeGrant() != nil {
		t.Errorf("preview = %v", got)
	}
	e.later.Store(int64(2 * time.Hour))
	if got := preview(g.GetGrantId()); blockedCodes(got) != "forge_grant_unusable@forge_grant_id" || got.GetForgeGrant().GetState() != grantInvalid || got.GetCanPublish() {
		t.Errorf("preview = %v", got)
	}
}

// bound returns an active grant and how its owner uses it to push.
func (e *grantEnv) bound(actions ...combinev1.ForgeGrantAction) grants.Use {
	e.t.Helper()
	id := e.give(newRepoGrant(actions...)).GetGrantId()
	answered[combinev1.ProvisionRepoResponse](e.t, e.provision(e.upstreamRequest(id)), 201)
	g := e.stored(id)
	return grants.Use{
		Grant: id, Revision: g.Revision, Action: domain.GrantPushBranch, Issuer: vectorIssuer, Actor: domain.Principal{Kind: domain.PrincipalUser, ID: "person-1"},
		ForgeRepoID: g.ForgeRepoID, RepoID: g.RepoID,
	}
}

var forgeOrbit = domain.ForgeRepoRef{Host: "git.example.test", Owner: "acme", Name: "orbit"}

func TestUseForgeGrant(t *testing.T) {
	try := func(e *grantEnv, u grants.Use) (bool, commonv1.ProvisioningErrorCode) {
		ran := false
		refused := e.people.Run(e.t.Context(), u, func(ctx context.Context, a *grants.Access) error {
			token, err := domain.ForgeTokenFrom(ctx)
			ran = err == nil && token == personToken && a.Repo.ID == u.ForgeRepoID
			return err
		})
		if refused != nil {
			return ran, refused.Code
		}
		return ran, 0
	}
	want := func(t *testing.T, e *grantEnv, u grants.Use, code commonv1.ProvisioningErrorCode) {
		t.Helper()
		if ran, got := try(e, u); got != code || ran != (code == 0) {
			t.Errorf("ran %t, refused with %s; want %s", ran, got, code)
		}
	}
	lead := domain.Principal{Kind: domain.PrincipalAgent, ID: "agent-1"}

	t.Run("each thing is checked", func(t *testing.T) {
		e := newGrantEnv(t)
		u := e.bound(actPush, actMerge)
		e.leads.leads = leadsOfPrj1()
		want(t, e, u, 0)
		for name, c := range map[string]struct {
			change func(*grants.Use)
			code   commonv1.ProvisioningErrorCode
		}{
			"another grant":      {func(u *grants.Use) { u.Grant = "x" }, codeConsent},
			"another revision":   {func(u *grants.Use) { u.Revision = 1 }, codeConfirm},
			"another action":     {func(u *grants.Use) { u.Action = domain.GrantSync }, codeConsent},
			"another repository": {func(u *grants.Use) { u.ForgeRepoID = "fake:x" }, codeConsent},
			"no repository":      {func(u *grants.Use) { u.ForgeRepoID = "" }, codeConsent},
			"another one here":   {func(u *grants.Use) { u.RepoID++ }, codeConsent},
			"another person":     {func(u *grants.Use) { u.Actor.ID = "person-2" }, codeConsent},
			"another issuer":     {func(u *grants.Use) { u.Issuer = "https://other-id.example.test" }, codeConsent},
			"an agent, no Lead": {func(u *grants.Use) {
				u.Issuer, u.Actor = "urn:workfort:hive:agents", domain.Principal{Kind: domain.PrincipalAgent, ID: "agent-2"}
			}, codeConsent},
			"an agent as a person":  {func(u *grants.Use) { u.Actor.Kind = domain.PrincipalAgent }, codeConsent},
			"a Lead":                {func(u *grants.Use) { u.Issuer, u.Actor = "urn:workfort:hive:agents", lead }, 0},
			"a Lead merges":         {func(u *grants.Use) { u.Issuer, u.Actor, u.Action = "urn:workfort:hive:agents", lead, domain.GrantMerge }, 0},
			"work that isn't there": {func(u *grants.Use) { u.Work = "x" }, codeConsent},
		} {
			t.Run(name, func(t *testing.T) {
				u := u
				c.change(&u)
				want(t, e, u, c.code)
			})
		}
		e.leads.err = domain.ErrProjectLeadsUnavailable
		u.Issuer, u.Actor = "urn:workfort:hive:agents", lead
		want(t, e, u, codeUnavailable)
	})
	t.Run("the merge policy holds", func(t *testing.T) {
		e := newGrantEnv(t)
		u := e.bound(actMerge)
		u.Action, u.Issuer, u.Actor = domain.GrantMerge, "urn:workfort:hive:agents", lead
		e.leads.leads = leadsOfPrj1()
		for _, c := range []struct {
			ceiling domain.MergeCeiling
			code    commonv1.ProvisioningErrorCode
		}{{domain.MergeCeilingLead, 0}, {domain.MergeCeilingHuman, codePolicy}, {domain.MergeCeilingUpstream, codePolicy}} {
			repo, err := e.st.GetRepoByID(t.Context(), u.RepoID)
			if err != nil {
				t.Fatal(err)
			}
			if c.ceiling != repo.MergeCeiling {
				if err := e.st.SetMergeCeiling(t.Context(), domain.MergeCeilingChange{RepoID: u.RepoID, Ceiling: c.ceiling, ExpectedRevision: repo.MergeCeilingRevision, At: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			want(t, e, u, c.code)
		}
	})
	t.Run("owner only", func(t *testing.T) {
		e := newGrantEnv(t)
		req := newRepoGrant(actPush)
		req.UserEligibility = combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_OWNER_ONLY
		id := e.give(req).GetGrantId()
		answered[combinev1.ProvisionRepoResponse](t, e.provision(e.upstreamRequest(id)), 201)
		g := e.stored(id)
		e.leads.leads = leadsOfPrj1()
		want(t, e, grants.Use{Grant: id, Revision: g.Revision, Action: domain.GrantPushBranch, Issuer: "urn:workfort:hive:agents", Actor: lead, ForgeRepoID: g.ForgeRepoID, RepoID: g.RepoID}, codeConsent)
	})
	t.Run("actions are only taken away", func(t *testing.T) {
		e := newGrantEnv(t)
		u := e.bound(actPush, actSync)
		if _, refused := e.people.Narrow(t.Context(), u.Grant, []domain.ForgeGrantAction{domain.GrantPushBranch}, "test"); refused != nil {
			t.Fatal(refused)
		}
		want(t, e, u, codeConsent)
		u.Action = domain.GrantSync
		want(t, e, u, codeConfirm)
		u.Revision = 3
		want(t, e, u, 0)
	})
	t.Run("queued work is checked again", func(t *testing.T) {
		e := newGrantEnv(t)
		u := e.bound(actPush)
		queue := func() string {
			id, refused := e.people.Enqueue(t.Context(), u, nil)
			if refused != nil {
				t.Fatal(refused)
			}
			return id
		}
		first, second := queue(), queue()
		run := u
		run.Work = first
		want(t, e, run, 0)
		want(t, e, run, codeConsent) // it ran already
		// person-1 leaves the team.
		team := hiveTeam("team-a", 9, 2, "prj-1")
		team.Members = team.Members[1:]
		e.setTeams(team)
		run.Work = second
		want(t, e, run, codeConsent)
		e.wantEnded(u.Grant, domain.GrantInvalidated)
	})
	for name, change := range map[string]func(e *grantEnv){
		"another owner": func(e *grantEnv) { e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) { r.Ref.Owner = "evil" }) },
		"visibility": func(e *grantEnv) {
			e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) { r.Visibility = domain.ForgePublic })
		},
		"no right to push": func(e *grantEnv) { e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) { r.CanPush = false }) },
		"it is gone":       func(e *grantEnv) { e.forge.Remove(forgeOrbit) },
		"no access":        func(e *grantEnv) { e.forge.SetAccounts(map[string]domain.ForgeAccount{}) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newGrantEnv(t)
			u := e.bound(actPush)
			change(e)
			code := codeConsent
			if name == "another owner" || name == "visibility" {
				code = codeConfirm // it isn't what they confirmed any more
			}
			want(t, e, u, code)
			e.wantEnded(u.Grant, domain.GrantInvalidated)
			want(t, e, u, codeConsent)

			// The check in the background finds it too.
			e = newGrantEnv(t)
			u = e.bound(actPush)
			change(e)
			e.people.Check(t.Context())
			e.wantEnded(u.Grant, domain.GrantInvalidated)
		})
	}
	t.Run("another name", func(t *testing.T) {
		e := newGrantEnv(t)
		u := e.bound(actPush)
		e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) { r.Ref.Name = "comet" })
		want(t, e, u, 0) // it is the same repository
		e.people.Check(t.Context())
		if g := e.stored(u.Grant); g.Name != "acme/comet" || g.Revision != u.Revision+1 || g.State != domain.GrantActive {
			t.Errorf("grant = %+v", g)
		}
	})
}

// The locks and transactions of a whole life, on each database.
func TestForgeGrantLife(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newGrantEnvOn(t, st)
		u := e.bound(actPush, actSync)
		work, refused := e.people.Enqueue(t.Context(), u, nil)
		if refused != nil {
			t.Fatal(refused)
		}
		u.Work = work
		if refused := e.people.Run(t.Context(), u, func(context.Context, *grants.Access) error { return nil }); refused != nil {
			t.Fatal(refused)
		}
		e.people.Check(t.Context())
		if g := e.stored(u.Grant); g.State != domain.GrantActive {
			t.Errorf("grant = %+v", g)
		}
		if _, refused := e.people.Narrow(t.Context(), u.Grant, []domain.ForgeGrantAction{domain.GrantSync}, "test"); refused != nil {
			t.Error(refused)
		}
		req := &combinev1.RevokeForgeGrantRequest{IdempotencyKey: "k-end"}
		answered[combinev1.RevokeForgeGrantResponse](t, e.postAs("person-1", "/forge-grants/"+u.Grant+"/revoke", req), 200)
		e.wantEnded(u.Grant, domain.GrantRevoked)
	})
}

func TestForgeGrantCheck(t *testing.T) {
	e := newGrantEnv(t)
	u := e.bound(actPush)
	req := newRepoGrant()
	req.IdempotencyKey = "k-2"
	waiting := e.give(req).GetGrantId()

	// Without teams nobody can say who left, so nothing ends.
	teams := e.teams
	e.setTeams()
	e.people.Check(t.Context())
	if g := e.stored(u.Grant); g.State != domain.GrantActive {
		t.Errorf("grant = %+v", g)
	}
	e.setTeams(teams...)
	e.later.Store(int64(time.Hour + time.Second))
	e.people.Check(t.Context())
	e.wantEnded(waiting, domain.GrantInvalidated)
	if g := e.stored(u.Grant); g.State != domain.GrantActive {
		t.Errorf("grant = %+v", g)
	}
	// The project goes to another team.
	e.setTeams(hiveTeam("team-a", 9, 2), hiveTeam("team-b", 1, 0, "prj-1"))
	e.people.Check(t.Context())
	e.wantEnded(u.Grant, domain.GrantInvalidated)
}

type grantImports struct {
	*importEnv
	*grantWorld
	ref domain.ForgeRepoRef
}

func newGrantImports(t *testing.T) *grantImports {
	t.Helper()
	src := gitsource.New(t)
	g := newGrantWorld(t, src.URL)
	g.ca = src.CAFile
	e := &grantImports{importEnv: newImports(t, importOptions{src: src, more: []func(context.Context, *provisioningEnv, *provisioning.Config) context.Context{g.connect(t)}}), grantWorld: g}
	e.ref = domain.ForgeRepoRef{Host: strings.TrimPrefix(src.URL, "https://"), Owner: "acme", Name: "app"}
	g.forge.Put(e.ref, domain.ForgeRepoSettings{}, nil)
	return e
}

// commit adds a commit to the source.
func (e *grantImports) commit() {
	stream := "commit refs/heads/trunk\ncommitter T <t@example.test> 1700000001 +0000\ndata 4\nnext\nfrom refs/heads/trunk^0\nM 100644 inline NEXT\ndata 1\nx\n\n"
	gitsource.Git(e.importEnv.t, stream, "--git-dir", filepath.Join(e.src.Dir, "acme/app.git"), "fast-import", "--quiet")
}

func (e *grantImports) giveSource() string {
	e.importEnv.t.Helper()
	req := newRepoGrant()
	req.Target = &combinev1.CreateForgeGrantRequest_RepositoryUrl{RepositoryUrl: e.src.URL + "/acme/app"}
	req.AllowedActions = []combinev1.ForgeGrantAction{actSync}
	return e.give(req).GetGrantId()
}

func (e *grantImports) startWith(id string) *httptest.ResponseRecorder {
	req := e.request()
	req.ForgeGrantId = id
	return e.post("/provisioning/imports", req)
}

func (e *grantImports) imported() string {
	e.importEnv.t.Helper()
	id := e.giveSource()
	op := answered[combinev1.StartImportResponse](e.importEnv.t, e.startWith(id), 202).GetOperation().GetOperationId()
	if g := e.untilState(op, statePublished).GetForgeGrant(); g.GetState() != grantActive || g.GetRepoId() == "" || g.GetProjectId() != "prj-1" || g.GetRevision() != 2 {
		e.importEnv.t.Errorf("grant = %v", g)
	}
	return id
}

func TestImportWithForgeGrant(t *testing.T) {
	t.Run("another repository", func(t *testing.T) {
		e := newGrantImports(t)
		e.forge.Change(e.ref, func(r *domain.ForgeRepoInfo) {})
		other := e.ref
		other.Name = "other"
		e.forge.Put(other, domain.ForgeRepoSettings{}, nil)
		req := newRepoGrant()
		req.Target = &combinev1.CreateForgeGrantRequest_RepositoryUrl{RepositoryUrl: e.src.URL + "/acme/other"}
		req.AllowedActions = []combinev1.ForgeGrantAction{actSync}
		wantRefusal(t, e.startWith(e.give(req).GetGrantId()), 403, codeConsent)
		e.nothingVisible("")
	})
	t.Run("the grant doesn't expire while the import holds it", func(t *testing.T) {
		e := newGrantImports(t)
		started, release := hold(e.src)
		id := e.giveSource()
		op := answered[combinev1.StartImportResponse](t, e.startWith(id), 202).GetOperation().GetOperationId()
		<-started
		e.grantWorld.later.Store(int64(2 * time.Hour))
		e.people.Check(t.Context())
		if g := e.stored(id); g.State != domain.GrantPending || g.Operation != op {
			t.Fatalf("grant = %+v", g)
		}
		release()
		if g := e.untilState(op, statePublished).GetForgeGrant(); g.GetState() != grantActive {
			t.Errorf("grant = %v", g)
		}
	})
	t.Run("it expires once the import is over", func(t *testing.T) {
		e := newGrantImports(t)
		started, release := hold(e.src)
		defer release()
		id := e.giveSource()
		op := answered[combinev1.StartImportResponse](t, e.startWith(id), 202).GetOperation().GetOperationId()
		<-started
		answered[combinev1.CancelImportResponse](t, e.cancelCall(op), 200)
		if g := e.stored(id); g.State != domain.GrantPending || g.Operation != "" {
			t.Errorf("grant = %+v", g)
		}
		e.grantWorld.later.Store(int64(2 * time.Hour))
		e.people.Check(t.Context())
		e.wantEnded(id, domain.GrantInvalidated)
	})
	t.Run("revoked while the import runs", func(t *testing.T) {
		e := newGrantImports(t)
		started, release := hold(e.src)
		id := e.giveSource()
		op := answered[combinev1.StartImportResponse](t, e.startWith(id), 202).GetOperation().GetOperationId()
		<-started
		answered[combinev1.RevokeForgeGrantResponse](t, e.postAs("person-1", "/forge-grants/"+id+"/revoke", &combinev1.RevokeForgeGrantRequest{IdempotencyKey: "k-end"}), 200)
		release()
		if got := e.untilState(op, stateFailed); got.GetError().GetCode() != codeConsent {
			t.Errorf("import = %v", got)
		}
		e.wantRepos()
	})
}

func TestSyncWithForgeGrant(t *testing.T) {
	main := func(e *grantImports) string {
		e.importEnv.t.Helper()
		out, err := exec.CommandContext(e.importEnv.t.Context(), "git", "-C", e.path("orbit"), "rev-parse", "trunk").Output()
		if err != nil {
			e.importEnv.t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	t.Run("uses the grant", func(t *testing.T) {
		e := newGrantImports(t)
		e.imported()
		before := main(e)
		e.commit()
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); err != nil {
			t.Fatal(err)
		}
		if main(e) == before || len(e.gitTokens) != 2 || e.gitTokens[0] != personToken {
			t.Errorf("not synced, with %d calls", len(e.gitTokens))
		}
		// No other way uses the access of the server.
		if _, err := e.be.PublishBranch(t.Context(), "orbit", backend.PublishBranchOptions{Branch: "x"}); !errors.Is(err, domain.ErrGrantNeeded) {
			t.Errorf("publish: %v", err)
		}
		if _, err := e.be.ForgeLive(t.Context(), "orbit"); !errors.Is(err, domain.ErrGrantNeeded) {
			t.Errorf("forge: %v", err)
		}
		other, on := e.src.URL+"/acme/other.git", true
		for _, req := range []backend.UpdateUpstreamRequest{{UpstreamURL: &other}, {UpstreamEvents: &on}} {
			if _, err := e.be.UpdateRepoUpstream(t.Context(), "orbit", req); !errors.Is(err, domain.ErrGrantNeeded) {
				t.Errorf("update: %v", err)
			}
		}
	})
	t.Run("the person leaves while it runs", func(t *testing.T) {
		e := newGrantImports(t)
		id := e.imported()
		before := main(e)
		e.commit()
		checked := make(chan struct{})
		e.beforeGit = func(ctx context.Context, args []string) {
			if args[0] != "fetch" {
				return
			}
			team := hiveTeam("team-a", 9, 2, "prj-1")
			team.Members = team.Members[1:]
			e.setTeams(team)
			go func() { defer close(checked); e.people.Check(context.WithoutCancel(ctx)) }()
			<-ctx.Done() // the end of the grant stops it
		}
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); err == nil {
			t.Error("the sync went on")
		} else if t.Logf("the sync: %v", err); len(e.gitTokens) != 2 {
			t.Fatalf("it didn't get to the fetch: %v", e.gitTokens)
		}
		<-checked
		e.wantEnded(id, domain.GrantInvalidated)
		if main(e) != before {
			t.Error("the commits are there")
		}
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); !errors.Is(err, domain.ErrGrantNeeded) {
			t.Errorf("another sync: %v", err)
		}
	})
	t.Run("the repository moves while it runs", func(t *testing.T) {
		e := newGrantImports(t)
		id := e.imported()
		before := main(e)
		e.commit()
		e.beforeGit = func(_ context.Context, args []string) {
			if args[0] == "fetch" {
				e.forge.Change(e.ref, func(r *domain.ForgeRepoInfo) { r.Ref.Owner = "evil" })
			}
		}
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); err == nil {
			t.Error("the sync went on")
		}
		e.wantEnded(id, domain.GrantInvalidated)
		if main(e) != before {
			t.Error("the commits are there")
		}
	})
}

// A private source has a token for the import, and the grant another one for later.
func TestImportPrivateSourceWithForgeGrant(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *sourceEnv {
		t.Helper()
		f := newPrivateForge(t)
		return newSources(t, importOptions{private: f, more: []func(context.Context, *provisioningEnv, *provisioning.Config) context.Context{
			func(ctx context.Context, e *provisioningEnv, pc *provisioning.Config) context.Context {
				be := backend.FromContext(ctx)
				people := grants.New(grants.Config{
					Store: e.st, Credentials: f.sources.Credentials, Gate: e.gate, Leads: &testLeads{}, Issuer: vectorIssuer,
					Forge: be.PersonForge, Origins: map[string]string{"github": f.src.URL},
				})
				be.SetGrants(people)
				pc.Grants, pc.CheckSync = people, backend.ValidateUpstreamSync
				return grants.WithContext(ctx, people)
			},
		}})
	}
	give := func(e *sourceEnv) string {
		e.t.Helper()
		req := newRepoGrant()
		req.Token, req.AllowedActions = markerToken, []combinev1.ForgeGrantAction{actSync}
		req.Target = &combinev1.CreateForgeGrantRequest_RepositoryUrl{RepositoryUrl: e.src.URL + "/" + privateName}
		return answered[combinev1.CreateForgeGrantResponse](e.t, e.postAs("person-1", "/forge-grants", req), 201).GetGrant().GetGrantId()
	}
	request := func(e *sourceEnv, ref, id string) *combinev1.StartImportRequest {
		req := e.request(ref)
		req.ForgeGrantId = id
		return req
	}
	stored := func(e *sourceEnv, id string) *domain.ForgeGrant {
		e.t.Helper()
		g, err := e.st.LockForgeGrant(e.t.Context(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		return g
	}
	usable := func(e *sourceEnv, id string) {
		e.t.Helper()
		c, err := e.st.LockForgeCredential(e.t.Context(), stored(e, id).Credential)
		if err != nil || c.State == domain.CredentialEnded || len(c.Secret.Ciphertext) == 0 {
			e.t.Errorf("the token of the grant = %+v, %v; want it kept", c, err)
		}
	}

	t.Run("published", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		started, release := e.f.hold()
		ref, id := e.source(), give(e)
		preview := e.previewed(func(r *combinev1.PreviewRepoProvisioningRequest) {
			r.Source, r.ForgeGrantId = &combinev1.PreviewRepoProvisioningRequest_ImportRef{ImportRef: ref}, id
		})
		if len(preview.GetBlockedReasons()) != 0 || preview.GetForgeGrant().GetGrantId() != id || preview.GetSource().GetSourceName() != privateName || preview.GetCanPublish() {
			t.Errorf("preview = %v", preview)
		}
		op := answered[combinev1.StartImportResponse](t, e.post("/provisioning/imports", request(e, ref, id)), 202).GetOperation().GetOperationId()
		<-started
		if g := stored(e, id); g.State != domain.GrantPending || g.Operation != op || !g.Import {
			t.Errorf("grant while the import runs = %+v", g)
		}
		again := answered[combinev1.StartImportResponse](t, e.post("/provisioning/imports", request(e, ref, id)), 202).GetOperation().GetOperationId()
		if again != op {
			t.Errorf("a repeated call has import %s, want %s", again, op)
		}
		release()
		g := e.untilState(op, statePublished).GetForgeGrant()
		if g.GetGrantId() != id || g.GetState() != grantActive || g.GetRepoId() == "" {
			t.Errorf("grant = %v", g)
		}
		repo, err := e.st.GetRepoByName(t.Context(), "orbit")
		if err != nil || !repo.UpstreamByGrant || repo.UpstreamURL != e.src.URL+"/"+privateName+".git" || !repo.Private {
			t.Errorf("repository = %+v, %v", repo, err)
		}
		e.tokenGone(ref)
		usable(e, id)
	})
	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		started, release := e.f.hold()
		defer release()
		ref, id := e.source(), give(e)
		op := answered[combinev1.StartImportResponse](t, e.post("/provisioning/imports", request(e, ref, id)), 202).GetOperation().GetOperationId()
		<-started
		answered[combinev1.CancelImportResponse](t, e.cancelCall(op), 200)
		if g := stored(e, id); g.State != domain.GrantPending || g.Operation != "" {
			t.Errorf("grant = %+v, want it given back", g)
		}
		e.tokenGone(ref)
		usable(e, id)
	})
	t.Run("a grant that can't be used leaves the reference", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		ref, id := e.source(), give(e)
		wantRefusal(t, e.post("/provisioning/imports", request(e, ref, "unknown")), 403, codeConsent)
		// Another repository took the name after the grant was given.
		e.f.set(func() { e.f.repoID = 501 })
		wantRefusal(t, e.post("/provisioning/imports", request(e, ref, id)), 403, codeConsent)
		e.unused(ref)
		e.nothingVisible("")
	})
	t.Run("another repository with this name", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		ref := e.source()
		e.f.set(func() { e.f.repoID = 501 })
		id := give(e)
		wantRefusal(t, e.post("/provisioning/imports", request(e, ref, id)), 403, codeConsent)
		if g := stored(e, id); g.State != domain.GrantPending || g.Operation != "" {
			t.Errorf("grant = %+v", g)
		}
		e.unused(ref)
		e.nothingVisible("")
	})
}
