package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

const (
	codeConflict    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT
	codeNameTaken   = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN
	codeChanged     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED
	codeInUse       = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE
	codeDenied      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	codeInvalid     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	codeUnavailable = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	codeUnknown     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN
	codeAudience    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED
	codePolicy      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED

	// An address, so that no test asks a name server.
	hookURL = "https://8.8.8.8/hook"
)

func (e *provisioningEnv) postAs(user, path string, m proto.Message) *httptest.ResponseRecorder {
	body, err := wire.Marshal(m)
	if err != nil {
		e.t.Error(err)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), "POST", "/api/v1"+path, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func (e *provisioningEnv) post(path string, m proto.Message) *httptest.ResponseRecorder {
	return e.postAs("service-flow", path, m)
}

func execution() *commonv1.DelegatedExecutionContext {
	return &commonv1.DelegatedExecutionContext{ActorIssuer: vectorIssuer, ActorSubject: "person-1", TeamId: "team-a", PlanId: "plan-1", RunId: "run-1", StepId: "repo"}
}

// repoRequest creates orbit for person-1 with the key k-repo.
func (e *provisioningEnv) repoRequest() *combinev1.ProvisionRepoRequest {
	return &combinev1.ProvisionRepoRequest{
		Context: execution(), IdempotencyKey: "k-repo", ProjectId: "prj-1",
		Repo:              &combinev1.CreateRepoRequest{Name: "orbit", Description: "An orbit", Private: true},
		MergePolicy:       commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES,
		RequestedAudience: commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM, ExpectedAudienceDigest: e.digest(),
	}
}

func (e *provisioningEnv) digest() string {
	e.t.Helper()
	body, _ := wire.Marshal(previewRequest())
	var resp combinev1.PreviewRepoProvisioningResponse
	if err := wire.Unmarshal(e.preview("service-flow", string(body)).Body.Bytes(), &resp); err != nil {
		e.t.Fatal(err)
	}
	return resp.GetAudience().GetDigest()
}

func answered[T any, M interface {
	*T
	proto.Message
}](t *testing.T, w *httptest.ResponseRecorder, status int) M {
	t.Helper()
	m := M(new(T))
	if w.Code != status {
		t.Fatalf("answer = %d %s, want %d", w.Code, w.Body, status)
	}
	if err := wire.Unmarshal(w.Body.Bytes(), m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (e *provisioningEnv) created() *combinev1.ProvisionRepoResponse {
	e.t.Helper()
	return answered[combinev1.ProvisionRepoResponse](e.t, e.post("/provisioning/repos", e.repoRequest()), http.StatusCreated)
}

func number(t *testing.T, id string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func deleteRequest(id string) *combinev1.ConditionalDeleteRepoRequest {
	return &combinev1.ConditionalDeleteRepoRequest{Context: execution(), IdempotencyKey: "k-clean", RepoId: id, ExpectedIdempotencyKey: "k-repo", ExpectedRevision: 1}
}

func (e *provisioningEnv) deleteRepo(req *combinev1.ConditionalDeleteRepoRequest) *httptest.ResponseRecorder {
	return e.post("/provisioning/repos/"+req.GetRepoId()+"/conditional-delete", req)
}

func (e *provisioningEnv) hookRequest(repoID string) *combinev1.ProvisionRepoWebhookRequest {
	return &combinev1.ProvisionRepoWebhookRequest{
		Context: execution(), IdempotencyKey: "k-hook", RepoId: repoID,
		Webhook: &combinev1.CreateRepoWebhookRequest{Url: hookURL, Events: []string{"push"}},
	}
}

func (e *provisioningEnv) path(name string) string { return filepath.Join(e.dir, "repos", name+".git") }

// wantRepos checks the records and the directories, and that nothing is left over.
func (e *provisioningEnv) wantRepos(names ...string) {
	e.t.Helper()
	repos, err := e.st.ListRepos(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	var got []string
	for _, r := range repos {
		got = append(got, r.Name)
		if _, err := os.Stat(filepath.Join(e.path(r.Name), "HEAD")); err != nil {
			e.t.Errorf("%s has no files: %v", r.Name, err)
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(names) {
		e.t.Errorf("repositories = %v, want %v", got, names)
	}
	entries, err := os.ReadDir(filepath.Join(e.dir, "repos"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		e.t.Fatal(err)
	}
	dirs := 0
	for _, d := range entries {
		if d.Name() != ".provisioning" {
			dirs++
		} else if left, _ := os.ReadDir(filepath.Join(e.dir, "repos", d.Name())); len(left) != 0 {
			e.t.Errorf("left over: %v", left)
		}
	}
	if dirs != len(names) {
		e.t.Errorf("%d directories for %d repositories: %v", dirs, len(names), entries)
	}
}

func TestProvisionRepo(t *testing.T) {
	t.Run("idempotent-replay", func(t *testing.T) {
		e := newProvisioningEnv(t)
		first := e.created()
		id := first.GetRepo().GetId()
		if first.GetRevision() != 1 || first.GetRepo().GetName() != "orbit" || !first.GetRepo().GetPrivate() || id == "" {
			t.Errorf("created = %v", first)
		}
		repo, err := e.st.GetRepoByName(t.Context(), "orbit")
		if err != nil {
			t.Fatal(err)
		}
		made, err := e.st.LockRepoUse(t.Context(), repo.ID)
		if err != nil {
			t.Fatal(err)
		}
		if ceiling := made.Ceiling; repo.ProjectID != "prj-1" || ceiling != domain.MergeCeiling(commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES) {
			t.Errorf("repository = %+v, ceiling %v, %v", repo, ceiling, err)
		}
		// Somebody changes it. The replay still has the first answer.
		repo.Description = "changed"
		if err := e.st.UpdateRepo(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
		if use, err := e.st.LockRepoUse(t.Context(), repo.ID); err != nil || use.Revision != 2 || use.Used || use.Origin.Subject != "person-1" || use.Origin.Issuer != vectorIssuer {
			t.Errorf("use = %+v, %v", use, err)
		}
		if again := e.created(); !proto.Equal(again, first) {
			t.Errorf("replay = %v, want %v", again, first)
		}
		e.wantRepos("orbit")
	})
	t.Run("a replay is authorized again", func(t *testing.T) {
		e := newProvisioningEnv(t)
		req := e.repoRequest()
		e.created()
		team := hiveTeam("team-a", 9, 2, "prj-1")
		team.Members = team.Members[1:]
		e.setTeams(team, e.teams[1])
		wantRefusal(t, e.post("/provisioning/repos", req), 403, codeDenied)
	})
	t.Run("a replay needs no new confirmation", func(t *testing.T) {
		e := newProvisioningEnv(t)
		req := e.repoRequest()
		first := e.created()
		e.setTeams(hiveTeam("team-a", 10, 2, "prj-1"), e.teams[1])
		if again := answered[combinev1.ProvisionRepoResponse](t, e.post("/provisioning/repos", req), 201); !proto.Equal(again, first) {
			t.Errorf("replay = %v", again)
		}
	})
	t.Run("idempotency-key-mismatch", func(t *testing.T) {
		e := newProvisioningEnv(t)
		first := e.created()
		other := e.repoRequest()
		other.Repo.Name = "comet"
		wantRefusal(t, e.post("/provisioning/repos", other), 409, codeConflict)
		e.wantRepos("orbit")
		if again := e.created(); !proto.Equal(again, first) {
			t.Errorf("replay = %v", again)
		}
	})
	t.Run("resource-name-taken", func(t *testing.T) {
		s := contractVector(t, "resource-name-taken")[0]
		for name, leave := range map[string]func(*provisioningEnv){
			"repository": func(e *provisioningEnv) {
				if err := e.st.CreateRepo(t.Context(), &domain.Repo{Name: "orbit"}); err != nil {
					t.Fatal(err)
				}
			},
			"directory without a record": func(e *provisioningEnv) {
				if err := os.MkdirAll(e.path("orbit"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(e.path("orbit"), "keep"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		} {
			e := newProvisioningEnv(t)
			req := e.repoRequest()
			leave(e)
			for range 2 {
				w := e.post("/provisioning/repos", req)
				wantRefusal(t, w, s.Expect.HTTPStatus, s.want(t).GetCode())
				if strings.Contains(w.Body.String(), "person") || !strings.Contains(w.Body.String(), s.want(t).GetMessage()) {
					t.Errorf("%s: answer = %s", name, w.Body)
				}
			}
			if name != "repository" {
				e.nothingCreated()
				if _, err := os.Stat(filepath.Join(e.path("orbit"), "keep")); err != nil {
					t.Error("the directory was changed")
				}
				// The key is free again.
				if err := os.RemoveAll(e.path("orbit")); err != nil {
					t.Fatal(err)
				}
				answered[combinev1.ProvisionRepoResponse](t, e.post("/provisioning/repos", req), 201)
				e.wantRepos("orbit")
			}
		}
	})
	for _, id := range []string{"repo-trunk-push-refused", "repo-audience-refused"} {
		t.Run(id, func(t *testing.T) {
			ran := 0
			for i, s := range contractVector(t, id) {
				if s.Route != "POST /api/v1/provisioning/repos" {
					continue
				}
				ran++
				e := newProvisioningEnv(t)
				var req combinev1.ProvisionRepoRequest
				if err := wire.Unmarshal(s.Request, &req); err != nil {
					t.Fatal(err)
				}
				req.ExpectedAudienceDigest = e.digest()
				w := e.postAs(s.Caller, "/provisioning/repos", &req)
				t.Logf("step %d: %d %s", i, w.Code, w.Body)
				wantRefusal(t, w, s.Expect.HTTPStatus, s.want(t).GetCode())
				e.wantRepos()
			}
			if ran == 0 {
				t.Error("no step ran")
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		type req = combinev1.ProvisionRepoRequest
		for name, c := range map[string]struct {
			change func(*req)
			status int
			code   commonv1.ProvisioningErrorCode
		}{
			"force push":       {func(r *req) { r.Repo.AllowTrunkForcePush = true }, 403, codePolicy},
			"upstream":         {func(r *req) { r.Repo.Upstream = "https://git.example.test/a/b" }, 503, codeUnavailable},
			"grant":            {func(r *req) { r.ForgeGrantId = "g" }, 503, codeUnavailable},
			"no key":           {func(r *req) { r.IdempotencyKey = " " }, 400, codeInvalid},
			"long key":         {func(r *req) { r.IdempotencyKey = strings.Repeat("k", 129) }, 400, codeInvalid},
			"no project":       {func(r *req) { r.ProjectId = "" }, 400, codeInvalid},
			"no policy":        {func(r *req) { r.MergePolicy = 0 }, 400, codeInvalid},
			"bad name":         {func(r *req) { r.Repo.Name = "a b" }, 400, codeInvalid},
			"no repo":          {func(r *req) { r.Repo = nil }, 400, codeInvalid},
			"not private":      {func(r *req) { r.Repo.Private = false }, 422, codeAudience},
			"no audience":      {func(r *req) { r.RequestedAudience = 0 }, 422, codeAudience},
			"other's project":  {func(r *req) { r.ProjectId = "prj-of-team-b" }, 403, codeDenied},
			"other issuer":     {func(r *req) { r.Context.ActorIssuer = "https://other.example.test" }, 403, codeDenied},
			"person not in it": {func(r *req) { r.Context.ActorSubject = "person-99" }, 403, codeDenied},
		} {
			t.Run(name, func(t *testing.T) {
				e := newProvisioningEnv(t)
				r := e.repoRequest()
				c.change(r)
				wantRefusal(t, e.post("/provisioning/repos", r), c.status, c.code)
				e.wantRepos()
			})
		}
	})
	t.Run("two at once", func(t *testing.T) {
		e := newProvisioningEnv(t)
		req := e.repoRequest()
		answers := make([]*httptest.ResponseRecorder, 6)
		var wg sync.WaitGroup
		for i := range answers {
			wg.Go(func() { answers[i] = e.post("/provisioning/repos", req) })
		}
		wg.Wait()
		for _, w := range answers {
			if w.Code != 201 || w.Body.String() != answers[0].Body.String() {
				t.Errorf("answer = %d %s, want %s", w.Code, w.Body, answers[0].Body)
			}
		}
		e.wantRepos("orbit")
	})
}

// Each capability is for its own operation, and for one team.
func TestProvisioningNeedsItsCapability(t *testing.T) {
	e := newProvisioningEnv(t)
	repo := e.created()
	id := repo.GetRepo().GetId()
	hook := answered[combinev1.ProvisionRepoWebhookResponse](t, e.post("/provisioning/webhooks", e.hookRequest(id)), 201)
	hookID := hook.GetWebhook().GetId()
	newRepo := e.repoRequest()
	newRepo.IdempotencyKey, newRepo.Repo.Name = "k-2", "comet"
	newHook := e.hookRequest(id)
	newHook.IdempotencyKey, newHook.Webhook.Url = "k-hook-2", hookURL+"2"
	calls := map[string]func(string) *httptest.ResponseRecorder{
		"repo-create":    func(u string) *httptest.ResponseRecorder { return e.postAs(u, "/provisioning/repos", newRepo) },
		"webhook-create": func(u string) *httptest.ResponseRecorder { return e.postAs(u, "/provisioning/webhooks", newHook) },
		"repo-conditional-delete": func(u string) *httptest.ResponseRecorder {
			return e.postAs(u, "/provisioning/repos/"+id+"/conditional-delete", deleteRequest(id))
		},
		"webhook-conditional-delete": func(u string) *httptest.ResponseRecorder {
			return e.postAs(u, fmt.Sprintf("/provisioning/webhooks/%d/conditional-delete", hookID), &combinev1.ConditionalDeleteRepoWebhookRequest{
				Context: execution(), IdempotencyKey: "k-clean-hook", WebhookId: hookID, ExpectedIdempotencyKey: "k-hook", ExpectedRevision: 1,
			})
		},
	}
	for name, call := range calls {
		for why, rule := range map[string]string{
			"no capability":  strings.Replace(delegationRule("service-flow", "team-a"), "combine:delegate:"+name+`"`, `combine:delegate:repo-preview"`, 1),
			"another team":   delegationRule("service-flow", "team-b"),
			"everything":     `{"repo": "*", "principals": ["service-flow"], "capabilities": ["*"]}`,
			"other service":  delegationRule("service-other", "team-a"),
			"only repo:read": `{"repo": "*", "principals": ["service-flow"], "capabilities": ["repo:read"]}`,
		} {
			e.policy(teamRule, rule)
			w := call("service-flow")
			t.Log(name, why)
			wantRefusal(t, w, 403, codeDenied)
		}
	}
	e.wantRepos("orbit")
	if hooks, err := e.st.ListWebhooksByRepoID(t.Context(), number(t, id)); err != nil || len(hooks) != 1 {
		t.Errorf("webhooks = %v, %v", hooks, err)
	}
}

func TestConditionalDeleteRepo(t *testing.T) {
	setUp := func(t *testing.T) (*provisioningEnv, int64, *combinev1.ConditionalDeleteRepoRequest) {
		e := newProvisioningEnv(t)
		id := e.created().GetRepo().GetId()
		return e, number(t, id), deleteRequest(id)
	}
	kept := func(t *testing.T, e *provisioningEnv, w *httptest.ResponseRecorder, status int, code commonv1.ProvisioningErrorCode) {
		t.Helper()
		wantRefusal(t, w, status, code)
		e.wantRepos("orbit")
	}
	t.Run("cleanup-unchanged", func(t *testing.T) {
		e, _, req := setUp(t)
		w := e.deleteRepo(req)
		if got := answered[combinev1.ConditionalDeleteRepoResponse](t, w, 200); got.GetRepoId() != req.GetRepoId() || got.GetAlreadyRemoved() {
			t.Errorf("answer = %v", got)
		}
		e.wantRepos()
		if again := e.deleteRepo(req); again.Code != 200 || again.Body.String() != w.Body.String() {
			t.Errorf("replay = %d %s, want %s", again.Code, again.Body, w.Body)
		}
		// The creation still has its original answer, and creates nothing.
		if again := e.created(); again.GetRepo().GetId() != req.GetRepoId() {
			t.Errorf("replay of the creation = %v", again)
		}
		e.wantRepos()
		req.IdempotencyKey = "k-clean-2"
		if got := answered[combinev1.ConditionalDeleteRepoResponse](t, e.deleteRepo(req), 200); !got.GetAlreadyRemoved() {
			t.Errorf("answer = %v", got)
		}
		// The name is free for another call.
		next := e.repoRequest()
		next.IdempotencyKey = "k-next"
		answered[combinev1.ProvisionRepoResponse](t, e.post("/provisioning/repos", next), 201)
		e.wantRepos("orbit")
	})
	t.Run("cleanup-concurrent-change", func(t *testing.T) {
		e, id, req := setUp(t)
		repo, err := e.st.GetRepoByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		repo.Private = false
		if err := e.st.UpdateRepo(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
		kept(t, e, e.deleteRepo(req), 409, codeChanged)
	})
	t.Run("cleanup-wrong-key", func(t *testing.T) {
		e, _, req := setUp(t)
		req.ExpectedIdempotencyKey = "k-other"
		kept(t, e, e.deleteRepo(req), 409, codeChanged)
	})
	t.Run("another person's key", func(t *testing.T) {
		e, _, req := setUp(t)
		req.Context.ActorSubject = "person-2"
		kept(t, e, e.deleteRepo(req), 409, codeChanged)
	})
	t.Run("cleanup-concurrent-use", func(t *testing.T) {
		for name, use := range map[string]func(*provisioningEnv, int64) error{
			"issue": func(e *provisioningEnv, id int64) error {
				author, err := e.st.UpsertIdentity(t.Context(), "person-2", "two", "Two", domain.IdentityTypeUser)
				if err != nil {
					return err
				}
				return e.st.CreateIssue(t.Context(), &domain.Issue{RepoID: id, AuthorID: author.ID, Title: "x"})
			},
			"webhook": func(e *provisioningEnv, id int64) error {
				hook, err := e.st.CreateWebhook(t.Context(), id, hookURL, 0, domain.WebhookFormatLegacy, true)
				if err != nil {
					return err
				}
				return e.st.DeleteWebhookForRepoByID(t.Context(), id, hook)
			},
			"push": func(e *provisioningEnv, id int64) error { return e.st.MarkRepoUsed(t.Context(), id) },
			"refs without a mark": func(e *provisioningEnv, _ int64) error {
				return commitTo(t, e.path("orbit"), "refs/tags/v1")
			},
		} {
			t.Run(name, func(t *testing.T) {
				e, id, req := setUp(t)
				if err := use(e, id); err != nil {
					t.Fatal(err)
				}
				kept(t, e, e.deleteRepo(req), 409, codeInUse)
			})
		}
	})
	t.Run("cleanup-emptied-is-still-used", func(t *testing.T) {
		e, id, req := setUp(t)
		if err := e.st.MarkRepoUsed(t.Context(), id); err != nil { // as the hook does
			t.Fatal(err)
		}
		if err := commitTo(t, e.path("orbit"), "refs/heads/x"); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), "git", "--git-dir", e.path("orbit"), "update-ref", "-d", "refs/heads/x").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		s := contractVector(t, "cleanup-emptied-is-still-used")[1]
		kept(t, e, e.deleteRepo(req), s.Expect.HTTPStatus, s.want(t).GetCode())
	})
	t.Run("cleanup-archive-uuid-mismatch", func(t *testing.T) {
		s := contractVector(t, "cleanup-archive-uuid-mismatch")[0]
		e, _, req := setUp(t)
		kept(t, e, e.post("/provisioning/repos/999/conditional-delete", req), s.Expect.HTTPStatus, s.want(t).GetCode())
		kept(t, e, e.post("/provisioning/webhooks/2/conditional-delete", &combinev1.ConditionalDeleteRepoWebhookRequest{Context: execution(), WebhookId: 1}), 400, codeInvalid)
	})
	t.Run("not created here", func(t *testing.T) {
		e, _, req := setUp(t)
		if err := e.st.CreateRepo(t.Context(), &domain.Repo{Name: "old", ProjectID: "prj-1"}); err != nil {
			t.Fatal(err)
		}
		old, err := e.st.GetRepoByName(t.Context(), "old")
		if err != nil {
			t.Fatal(err)
		}
		if use, err := e.st.LockRepoUse(t.Context(), old.ID); err != nil || !use.Used {
			t.Errorf("an ordinary repository isn't used: %+v, %v", use, err)
		}
		req.RepoId = fmt.Sprint(old.ID)
		wantRefusal(t, e.deleteRepo(req), 409, codeChanged)
		if _, err := e.st.GetRepoByName(t.Context(), "old"); err != nil {
			t.Error(err)
		}
	})
}

// commitTo creates a ref with one commit in a bare repository.
func commitTo(t *testing.T, path, ref string) error {
	t.Helper()
	tree, err := exec.CommandContext(t.Context(), "git", "--git-dir", path, "mktree").Output()
	if err != nil {
		return err
	}
	commit, err := exec.CommandContext(t.Context(), "git", "--git-dir", path, "-c", "user.name=t", "-c", "user.email=t@example.test",
		"commit-tree", "-m", "one", strings.TrimSpace(string(tree))).Output()
	if err != nil {
		return err
	}
	return exec.CommandContext(t.Context(), "git", "--git-dir", path, "update-ref", ref, strings.TrimSpace(string(commit))).Run()
}

func TestProvisionWebhook(t *testing.T) {
	e := newProvisioningEnv(t)
	repo := e.created().GetRepo()
	id := repo.GetId()
	req := e.hookRequest(id)
	w := e.post("/provisioning/webhooks", req)
	hook := answered[combinev1.ProvisionRepoWebhookResponse](t, w, 201)
	if hook.GetRevision() != 1 || hook.GetWebhook().GetUrl() != hookURL {
		t.Errorf("webhook = %v", hook)
	}
	if again := e.post("/provisioning/webhooks", req); again.Code != 201 || again.Body.String() != w.Body.String() {
		t.Errorf("replay = %d %s", again.Code, again.Body)
	}
	if use, err := e.st.LockRepoUse(t.Context(), number(t, id)); err != nil || use.Used || use.Revision != 1 {
		t.Errorf("the webhook of the run counts as a use or change: %+v, %v", use, err)
	}
	dup := e.hookRequest(id)
	dup.IdempotencyKey = "k-hook-2"
	wantRefusal(t, e.post("/provisioning/webhooks", dup), 409, codeNameTaken)
	for _, change := range []func(*combinev1.CreateRepoWebhookRequest){
		func(r *combinev1.CreateRepoWebhookRequest) { r.Url = "http://127.0.0.1/x" },
		func(r *combinev1.CreateRepoWebhookRequest) { r.Events = nil },
		func(r *combinev1.CreateRepoWebhookRequest) { r.Events = []string{"nothing"} },
	} {
		bad := e.hookRequest(id)
		bad.IdempotencyKey = "k-bad"
		change(bad.Webhook)
		wantRefusal(t, e.post("/provisioning/webhooks", bad), 400, codeInvalid)
	}
	// Another run, whose person has no webhook:admin.
	other := e.hookRequest(id)
	other.IdempotencyKey, other.Context.RunId, other.Webhook.Url = "k-hook-3", "run-2", hookURL+"3"
	wantRefusal(t, e.post("/provisioning/webhooks", other), 403, codeDenied)

	// The repository is kept while it has a webhook.
	wantRefusal(t, e.deleteRepo(deleteRequest(id)), 409, codeInUse)
	remove := &combinev1.ConditionalDeleteRepoWebhookRequest{
		Context: execution(), IdempotencyKey: "k-clean-hook", WebhookId: hook.GetWebhook().GetId(), ExpectedIdempotencyKey: "k-other", ExpectedRevision: 1,
	}
	path := fmt.Sprintf("/provisioning/webhooks/%d/conditional-delete", remove.GetWebhookId())
	wantRefusal(t, e.post(path, remove), 409, codeChanged)
	remove.ExpectedIdempotencyKey = "k-hook"
	remove.ExpectedRevision = 2
	wantRefusal(t, e.post(path, remove), 409, codeChanged)
	remove.ExpectedRevision = 1
	first := e.post(path, remove)
	if got := answered[combinev1.ConditionalDeleteRepoWebhookResponse](t, first, 200); got.GetAlreadyRemoved() || got.GetWebhookId() != remove.GetWebhookId() {
		t.Errorf("answer = %v", got)
	}
	if again := e.post(path, remove); again.Code != 200 || again.Body.String() != first.Body.String() {
		t.Errorf("replay = %d %s", again.Code, again.Body)
	}
	answered[combinev1.ConditionalDeleteRepoResponse](t, e.deleteRepo(deleteRequest(id)), 200)
	e.wantRepos()
}

// steps calls at before and after every step that changes files.
type steps struct {
	domain.RepoFiles
	at func(string) error
}

func (s steps) around(name string, do func() error) error {
	if err := s.at("before " + name); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	return s.at("after " + name)
}

func (s steps) Stage(ctx context.Context, op, description, format string) (staged domain.StagedRepo, err error) {
	err = s.around("stage", func() error {
		staged, err = s.RepoFiles.Stage(ctx, op, description, format)
		return err
	})
	return staged, err
}

func (s steps) Publish(staged domain.StagedRepo, name string) error {
	return s.around("publish", func() error { return s.RepoFiles.Publish(staged, name) })
}

func (s steps) Discard(staged domain.StagedRepo) error {
	return s.around("discard", func() error { return s.RepoFiles.Discard(staged) })
}

func (s steps) Retire(op, name string) error {
	return s.around("retire", func() error { return s.RepoFiles.Retire(op, name) })
}

func (s steps) Clean(op string) error {
	return s.around("clean", func() error { return s.RepoFiles.Clean(op) })
}

func (s steps) Withdraw(op, name string) error {
	return s.around("withdraw", func() error { return s.RepoFiles.Withdraw(op, name) })
}

func openFileStore(t *testing.T, dir string) domain.Store {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(dir, "combine.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// A server that is cut off leaves what is on the disk at that moment. The next one
// starts on a copy of it, and the same call goes on.
func TestProvisioningCrash(t *testing.T) {
	dir := t.TempDir()
	copies := map[string]string{}
	phase := "create"
	e := startProvisioningEnv(t, openFileStore(t, dir), dir, func(f domain.RepoFiles) domain.RepoFiles {
		return steps{f, func(step string) error {
			to := filepath.Join(t.TempDir(), "copy")
			copies[phase+" "+step] = to
			return os.CopyFS(to, os.DirFS(dir))
		}}
	})
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"), hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	create := e.repoRequest()
	first := e.created()
	remove := deleteRequest(first.GetRepo().GetId())
	phase = "delete"
	answered[combinev1.ConditionalDeleteRepoResponse](t, e.deleteRepo(remove), 200)
	for _, want := range []string{"create after stage", "create before publish", "create after publish", "create before discard", "delete before retire", "delete after retire", "delete before clean", "delete after clean"} {
		if copies[want] == "" {
			t.Errorf("no copy %s: %v", want, copies)
		}
	}
	for step, dir := range copies {
		for _, recovered := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, recovered %t", step, recovered), func(t *testing.T) {
				saved := os.DirFS(dir)
				dir := filepath.Join(t.TempDir(), "copy")
				if err := os.CopyFS(dir, saved); err != nil {
					t.Fatal(err)
				}
				next := startProvisioningEnv(t, openFileStore(t, dir), dir, nil)
				if recovered {
					if err := next.service.Recover(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				var id string
				if strings.HasPrefix(step, "create") {
					w := next.post("/provisioning/repos", create)
					got := answered[combinev1.ProvisionRepoResponse](t, w, 201)
					if again := next.post("/provisioning/repos", create); again.Body.String() != w.Body.String() {
						t.Errorf("replay = %s, want %s", again.Body, w.Body)
					}
					if recovered {
						next.wantRepos("orbit")
					}
					id = got.GetRepo().GetId()
				} else {
					id = remove.GetRepoId()
				}
				if got := answered[combinev1.ConditionalDeleteRepoResponse](t, next.deleteRepo(deleteRequest(id)), 200); got.GetAlreadyRemoved() {
					t.Errorf("answer = %v", got)
				}
				if recovered {
					next.wantRepos()
				} else if _, err := os.Stat(next.path("orbit")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the directory is still there: %v", err)
				}
			})
		}
	}
}

// If Combine can't tell whether its change was saved, the same call finds out.
func TestUnknownOutcomeReconciles(t *testing.T) {
	want := contractVector(t, "unknown-outcome-reconciles")[0]
	broken := true
	dir := t.TempDir()
	e := startProvisioningEnv(t, openTestStore(t), dir, func(f domain.RepoFiles) domain.RepoFiles {
		return steps{f, func(step string) error {
			if broken && (step == "after publish" || step == "before withdraw") {
				return errors.New("the disk is gone")
			}
			return nil
		}}
	})
	e.setTeams(hiveTeam("team-a", 9, 2, "prj-1"))
	e.policy(teamRule, delegationRule("service-flow", "team-a"))
	req := e.repoRequest()
	w := e.post("/provisioning/repos", req)
	wantRefusal(t, w, want.Expect.HTTPStatus, want.want(t).GetCode())
	var refusal commonv1.ProvisioningError
	if err := wire.Unmarshal(w.Body.Bytes(), &refusal); err != nil || refusal.GetOperationId() == "" || refusal.GetCode() != codeUnknown {
		t.Errorf("answer = %s", w.Body)
	}
	other := e.repoRequest()
	other.Repo.Description = "another request"
	wantRefusal(t, e.post("/provisioning/repos", other), 409, codeConflict)
	broken = false
	answered[combinev1.ProvisionRepoResponse](t, e.post("/provisioning/repos", req), 201)
	e.wantRepos("orbit")
}
