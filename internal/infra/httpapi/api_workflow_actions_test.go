package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/app/workflow"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/gitsource"
)

const (
	codeHeadChanged = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_HEAD_CHANGED
	codeStalePolicy = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE
	codeLost        = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN

	actPR = combinev1.ForgeGrantAction_FORGE_GRANT_ACTION_OPEN_PULL_REQUEST

	// writerRule gives everybody in the team what publishing and merging needs.
	writerRule = `{"principals": ["*"], "grants": [
		{"permission": "combine:pr:write", "scope": {"repo": "self"}},
		{"permission": "combine:repo:write", "scope": {"repo": "self"}},
		{"permission": "combine:pr:merge", "scope": {"repo": "self"}}]}`
)

// workflowEnv has the repository orbit of prj-1, which Combine created on the forge with
// the grant of person-1. lead-1 is the Lead of prj-1. Here, wi-1-change is two commits
// ahead of main. The forge has main, unless it is empty.
type workflowEnv struct {
	*grantEnv
	actions *workflow.Service
	stop    context.CancelFunc
	repo    *domain.Repo
	grant   *domain.ForgeGrant
	// base, first and head are commits, and pr is the number of the pull request here.
	base, first, head string
	pr                int64
}

func newWorkflowEnv(t *testing.T, empty bool, eligibility combinev1.ForgeGrantEligibility, actions ...combinev1.ForgeGrantAction) *workflowEnv {
	t.Helper()
	g := newGrantWorld(t, "https://git.example.test")
	e := &workflowEnv{}
	e.stop = func() {}
	start := func(ctx context.Context, p *provisioningEnv, _ *provisioning.Config) context.Context {
		return workflow.WithContext(ctx, e.start(ctx, p, g))
	}
	e.grantEnv = &grantEnv{startProvisioningServer(t, openTestStore(t), t.TempDir(), nil, backend.BackendConfig{ProjectLeads: g.leads}, nil, nil, g.connect(t), start), g}
	t.Cleanup(func() { e.stop(); e.actions.Close(); e.wantNoToken() })
	team := hiveTeam("team-a", 9, 2, "prj-1")
	team.Members = append(team.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "lead-1"}})
	team.Projects[0].LeadAgentIDs = []string{"lead-1"}
	e.setTeams(team, hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	e.leads.leads = domain.NewProjectLeads([]domain.Team{team})
	e.policy(teamRule, writerRule, delegationRule("service-flow", "team-a"))

	give := newRepoGrant(actions...)
	give.UserEligibility = eligibility
	id := e.give(give).GetGrantId()
	answered[combinev1.ProvisionRepoResponse](t, e.provision(e.upstreamRequest(id)), 201)
	e.grant = e.stored(id)
	var err error
	if e.repo, err = e.st.GetRepoByID(t.Context(), e.grant.RepoID); err == nil {
		e.repo.AllowSquashMerge, e.repo.AllowMergeCommit, e.repo.AllowRebaseMerge = true, true, true
		err = e.st.UpdateRepo(t.Context(), e.repo)
	}
	if err != nil {
		t.Fatal(err)
	}

	e.remote = filepath.Join(t.TempDir(), "remote.git")
	gitsource.Git(t, "", "init", "-q", "--bare", "-b", "main", e.remote)
	commit := func(branch, from, name string) string {
		stream := "commit refs/heads/" + branch + "\nauthor T <t@example.test> 1700000000 +0000\ncommitter T <t@example.test> 1700000000 +0000\ndata 5\nadd " + name + "\n"
		if from != "" {
			stream += "from " + from + "\n"
		}
		stream += "M 100644 inline " + name + "\ndata 2\nx\n\n"
		gitsource.Git(t, stream, "--git-dir", e.here(), "fast-import", "--quiet", "--force")
		return e.at(e.here(), branch)
	}
	e.base = commit("main", "", "a")
	gitsource.Git(t, "", "--git-dir", e.here(), "symbolic-ref", "HEAD", "refs/heads/main")
	e.first = commit("wi-1-change", e.base, "b")
	e.head = commit("wi-1-change", e.first, "c")
	if !empty {
		e.push(e.base, "main")
		e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) { r.DefaultBranch = "main" })
	}
	if _, err := e.st.UpsertIdentity(t.Context(), "agent-1", "agent-1", "agent-1", "agent"); err != nil {
		t.Fatal(err)
	}
	pr := &domain.PullRequest{RepoID: e.repo.ID, AuthorID: "agent-1", Title: "Fix", SourceBranch: "wi-1-change", TargetBranch: "main", Status: domain.PullRequestStatusOpen}
	if err := e.st.CreatePullRequest(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	e.pr = pr.Number
	return e
}

func (e *workflowEnv) start(ctx context.Context, p *provisioningEnv, g *grantWorld) *workflow.Service {
	ctx, e.stop = context.WithCancel(ctx)
	e.actions = workflow.New(ctx, workflow.Config{
		Store: p.st, Gate: p.gate, Grants: g.people, Backend: g.be, Wait: 10 * time.Second,
		Now: func() time.Time { return time.Now().Add(time.Duration(g.later.Load())) },
	})
	return e.actions
}

func leadsWorkflow(t *testing.T) *workflowEnv {
	return newWorkflowEnv(t, false, combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS, actSync, actPush, actPR, actMerge)
}

func (e *workflowEnv) here() string { return e.path("orbit") }

func (e *workflowEnv) at(dir, branch string) string {
	return gitsource.Git(e.t, "", "--git-dir", dir, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
}

// push is a push of somebody else to the forge.
func (e *workflowEnv) push(commit, branch string) {
	e.t.Helper()
	gitsource.Git(e.t, "", "--git-dir", e.here(), "push", "-q", "--force", e.remote, commit+":refs/heads/"+branch)
	e.forge.SetBranchHead(forgeOrbit, branch, commit)
}

// other makes a commit on top of base that nobody reviewed.
func (e *workflowEnv) other(branch, from string) string {
	gitsource.Git(e.t, "commit refs/heads/"+branch+"\ncommitter T <t@example.test> 1700000009 +0000\ndata 5\nother\nfrom "+from+"\nM 100644 inline z\ndata 2\nz\n\n",
		"--git-dir", e.here(), "fast-import", "--quiet", "--force")
	return e.at(e.here(), branch)
}

// onlyHere makes orbit a repository without an upstream, for merges here.
func (e *workflowEnv) onlyHere() {
	e.t.Helper()
	e.repo.UpstreamURL = ""
	if err := e.st.UpdateRepo(e.t.Context(), e.repo); err != nil {
		e.t.Fatal(err)
	}
}

func (e *workflowEnv) ceiling(c domain.MergeCeiling) int64 {
	e.t.Helper()
	repo, err := e.st.GetRepoByID(e.t.Context(), e.repo.ID)
	if err == nil && repo.MergeCeiling != c {
		err = e.st.SetMergeCeiling(e.t.Context(), domain.MergeCeilingChange{RepoID: repo.ID, Ceiling: c, ExpectedRevision: repo.MergeCeilingRevision, At: time.Now()})
	}
	if err == nil {
		repo, err = e.st.GetRepoByID(e.t.Context(), e.repo.ID)
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return repo.MergeCeilingRevision
}

var (
	anyPR       = regexp.MustCompile(`("pr_number":\s*)"(\d+)"`)
	anyRevision = regexp.MustCompile(`("expected_grant_revision":\s*)"(\d+)"`)
)

// vector returns the steps of a vector about the repository, grant and commits here.
func (e *workflowEnv) vector(id string) []contractStep {
	e.t.Helper()
	fill := func(raw json.RawMessage) json.RawMessage {
		s := strings.NewReplacer(
			`"102"`, `"`+repoID(e.repo)+`"`, `"101"`, `"`+repoID(e.repo)+`"`, "gh-901", e.grant.ForgeRepoID, "gh-900", e.grant.ForgeRepoID,
			"gh-950", e.grant.ForgeRepoID, "grant-1", e.grant.ID, strings.Repeat("1", 40), e.head,
		).Replace(string(raw))
		s = anyRevision.ReplaceAllString(s, `${1}"`+int64String(e.grant.Revision)+`"`)
		if strings.Contains(s, `"provider": "combine"`) {
			s = anyPR.ReplaceAllString(s, `${1}"`+int64String(e.pr)+`"`)
		}
		return json.RawMessage(s)
	}
	steps := contractVector(e.t, id)
	for i := range steps {
		steps[i].Request, steps[i].Expect.Response = fill(steps[i].Request), fill(steps[i].Expect.Response)
	}
	return steps
}

func int64String(n int64) string { b, _ := json.Marshal(n); return string(b) }

func (e *workflowEnv) send(caller, path string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), "POST", "/api/v1"+path, strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+caller)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return e.answer(w)
}

// step makes the call of a step, and checks its answer but for what nobody can know.
func (e *workflowEnv) step(s contractStep, skip ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	path := strings.TrimPrefix(s.Route, "POST /api/v1")
	w := e.send(strings.Split(s.Caller, ",")[0], path, s.Request)
	wantVector(e.t, s, w, append(skip, "message", "operation_id")...)
	return w
}

func (e *workflowEnv) wantRemote(branch, commit string) {
	e.t.Helper()
	if got := e.at(e.remote, branch); got != commit {
		e.t.Errorf("%s on the forge = %q, want %q", branch, got, commit)
	}
}

func (e *workflowEnv) wantNotMerged() {
	e.t.Helper()
	pr, err := e.st.GetPullRequestByNumber(e.t.Context(), e.repo.ID, e.pr)
	if err != nil || pr.Status != domain.PullRequestStatusOpen || e.at(e.here(), "main") != e.base {
		e.t.Errorf("pull request = %+v, %v, main %s", pr, err, e.at(e.here(), "main"))
	}
}

func (e *workflowEnv) publishRequest() *combinev1.PublishForkBranchRequest {
	var req combinev1.PublishForkBranchRequest
	if err := wire.Unmarshal(e.vector("lead-publishes-as-lead")[0].Request, &req); err != nil {
		e.t.Fatal(err)
	}
	return &req
}

func (e *workflowEnv) prRequest() *combinev1.CreateUpstreamPullRequestRequest {
	var req combinev1.CreateUpstreamPullRequestRequest
	if err := wire.Unmarshal(e.vector("publish-pr-lost-answer")[0].Request, &req); err != nil {
		e.t.Fatal(err)
	}
	return &req
}

func (e *workflowEnv) mergeRequest(forge bool, revision int64) *combinev1.WorkflowMergeRequest {
	id := "merge-human-only-direct"
	step := 0
	if forge {
		id, step = "merge-forge-needs-grant", 1
	}
	var req combinev1.WorkflowMergeRequest
	if err := wire.Unmarshal(e.vector(id)[step].Request, &req); err != nil {
		e.t.Fatal(err)
	}
	req.Context.PolicyRevision = revision
	return &req
}

func (e *workflowEnv) act(path string, req proto.Message) *httptest.ResponseRecorder {
	return e.answer(e.post("/workflow-actions/"+path, req))
}

func (e *workflowEnv) status(like *commonv1.WorkflowActionContext, id string) *combinev1.GetForgeOperationResponse {
	e.t.Helper()
	return answered[combinev1.GetForgeOperationResponse](e.t, e.act("operations/"+id+"/status", &combinev1.GetForgeOperationRequest{Context: like, OperationId: id}), 200)
}

// forgePR opens pull request 8 on the forge, from wi-1-change into main.
func (e *workflowEnv) forgePR() domain.ForgePR {
	e.push(e.head, "wi-1-change")
	pr := domain.ForgePR{
		Number: 8, Title: "Fix", State: domain.ForgePRStateOpen, Author: "person-one", SourceBranch: "wi-1-change", TargetBranch: "main",
		HeadSHA: e.head, HeadRepo: "acme/orbit", CreatedAt: time.Now(),
	}
	e.forge.PutPR(forgeOrbit, pr)
	return pr
}

func TestWorkflowActionVectors(t *testing.T) {
	const ownerOnly = combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_OWNER_ONLY
	const forLeads = combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS
	notPushed := func(e *workflowEnv) {
		e.t.Helper()
		e.wantRemote("wi-1-change", "")
		e.wantRemote("main", e.base)
	}

	t.Run("lead-publishes-as-lead", func(t *testing.T) {
		e := leadsWorkflow(t)
		s := e.vector("lead-publishes-as-lead")[0]
		w := e.step(s)
		e.wantRemote("wi-1-change", e.head)
		a := e.audits()
		if i := slices.IndexFunc(a, func(a *domain.DelegationAudit) bool { return a.Operation == domain.CapDelegateWorkflowPublish }); i < 0 ||
			a[i].ActorSubject != "lead-1" || a[i].ActorKind != domain.PrincipalAgent || a[i].WorkItemID != "wi-1" || a[i].RunID != "" {
			t.Errorf("audit = %+v", a)
		}
		// The same call again is the same operation.
		again := e.step(s)
		one, two := answered[combinev1.PublishForkBranchResponse](t, w, 200), answered[combinev1.PublishForkBranchResponse](t, again, 200)
		if !proto.Equal(one, two) {
			t.Errorf("replay = %v, want %v", two, one)
		}
	})
	t.Run("import-read-is-not-publish", func(t *testing.T) {
		e := leadsWorkflow(t)
		s := e.vector("import-read-is-not-publish")[0]
		s.Request = json.RawMessage(strings.ReplaceAll(string(s.Request), e.grant.ID, "import-1"))
		e.step(s)
		notPushed(e)
	})
	t.Run("grant-departure-while-queued", func(t *testing.T) {
		e := leadsWorkflow(t)
		// It is queued behind another one of the same repository.
		first := e.publishRequest()
		first.IdempotencyKey, first.Context.Target.BaseRef = "k-before", "before"
		ready, goOn := make(chan struct{}), make(chan struct{})
		var once bool
		e.beforeGit = func(context.Context, []string) {
			if !once {
				once = true
				close(ready)
				<-goOn
			}
		}
		done := make(chan *httptest.ResponseRecorder, 2)
		go func() { done <- e.act("publish-branch", first) }()
		select {
		case <-ready:
		case w := <-done:
			t.Fatalf("the first one ended: %d %s", w.Code, w.Body)
		}
		go func() { done <- e.act("publish-branch", e.publishRequest()) }()
		for {
			open, err := e.st.ListOpenWorkflowActions(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(open) == 2 && open[1].Work != "" {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		team := e.teams[0]
		team.Members = slices.DeleteFunc(slices.Clone(team.Members), func(m domain.TeamMember) bool { return m.ID == "person-1" })
		e.setTeams(team, e.teams[1])
		close(goOn)
		<-done
		<-done
		e.step(e.vector("grant-departure-while-queued")[1])
		notPushed(e)
		e.wantEnded(e.grant.ID, domain.GrantInvalidated)
	})
	t.Run("grant-revision-stale", func(t *testing.T) {
		e := leadsWorkflow(t)
		s := e.vector("grant-revision-stale")[1]
		if _, refused := e.people.Narrow(t.Context(), e.grant.ID, []domain.ForgeGrantAction{domain.GrantMerge}, "test"); refused != nil {
			t.Fatal(refused)
		}
		e.step(s)
		notPushed(e)
	})
	t.Run("grant-owner-only", func(t *testing.T) {
		e := newWorkflowEnv(t, false, ownerOnly, actSync, actPush)
		e.step(e.vector("grant-owner-only")[0])
		notPushed(e)
	})
	t.Run("consent-revoked-before-pr", func(t *testing.T) {
		e := leadsWorkflow(t)
		s := e.vector("consent-revoked-before-pr")
		e.step(s[0])
		if _, refused := e.people.Narrow(t.Context(), e.grant.ID, []domain.ForgeGrantAction{domain.GrantOpenPullRequest}, "test"); refused != nil {
			t.Fatal(refused)
		}
		e.step(s[2])
		if n := e.forge.PRCount(forgeOrbit); n != 0 {
			t.Errorf("%d pull requests", n)
		}
		e.wantRemote("wi-1-change", e.head)
	})
	for name, change := range map[string]func(r *domain.ForgeRepoInfo){
		"owner":      func(r *domain.ForgeRepoInfo) { r.Ref.Owner = "evil" },
		"visibility": func(r *domain.ForgeRepoInfo) { r.Visibility = domain.ForgePublic },
	} {
		t.Run("publication-target-drift/"+name, func(t *testing.T) {
			e := leadsWorkflow(t)
			e.forge.Change(forgeOrbit, change)
			e.step(e.vector("publication-target-drift")[1])
			notPushed(e)
		})
	}
	t.Run("approval-stale-head", func(t *testing.T) {
		e := leadsWorkflow(t)
		s := e.vector("approval-stale-head")[1]
		other := e.other("other", e.head)
		e.push(other, "wi-1-change")
		s.Expect.Response = json.RawMessage(strings.ReplaceAll(string(s.Expect.Response), strings.Repeat("2", 40), other))
		e.step(s)
		if n := e.forge.PRCount(forgeOrbit); n != 0 {
			t.Errorf("%d pull requests", n)
		}
	})
	t.Run("publish-pr-lost-answer", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.push(e.head, "wi-1-change")
		e.forge.PutPR(forgeOrbit, domain.ForgePR{Number: 41, State: domain.ForgePRStateClosed, SourceBranch: "x", TargetBranch: "main"})
		e.forge.SetPRCreateHook(forgeOrbit, func(*domain.ForgePR) error { return errors.New("connection reset") })
		for _, s := range e.vector("publish-pr-lost-answer") {
			e.step(s)
		}
		if n := e.forge.PRCount(forgeOrbit); n != 2 {
			t.Errorf("%d pull requests, want the old one and one new", n)
		}
		if pr := e.forge.PR(forgeOrbit, 42); pr == nil || pr.Title != "Fix the parser" || pr.Body != "Handles an empty list." {
			t.Errorf("pull request = %+v", pr)
		}
	})
	t.Run("queued-write-checked-again", func(t *testing.T) {
		e := leadsWorkflow(t)
		s := e.vector("queued-write-checked-again")
		e.stop()
		e.actions.Close() // nothing runs it now
		w := e.step(s[0])
		id := answered[combinev1.PublishForkBranchResponse](t, w, 200).GetOperation().GetOperationId()
		if _, refused := e.people.Narrow(t.Context(), e.grant.ID, []domain.ForgeGrantAction{domain.GrantPushBranch}, "test"); refused != nil {
			t.Fatal(refused)
		}
		// Another server goes on with it.
		next := e.start(e.routerCtx, e.provisioningEnv, e.grantWorld)
		if err := next.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		next.Check(t.Context())
		for a, err := e.st.GetWorkflowAction(t.Context(), id); err != nil || a.Open(); a, err = e.st.GetWorkflowAction(t.Context(), id) {
			time.Sleep(5 * time.Millisecond)
		}
		status := s[2]
		status.Request = json.RawMessage(strings.ReplaceAll(string(status.Request), "op-push", id))
		status.Route = strings.ReplaceAll(status.Route, "op-push", id)
		e.step(status)
		notPushed(e)
	})
	t.Run("first-push", func(t *testing.T) {
		e := newWorkflowEnv(t, true, forLeads, actPush)
		e.ceiling(domain.MergeCeilingLead)
		e.head = e.base
		e.step(e.vector("first-push")[0])
		e.wantRemote("main", e.base)
	})
	t.Run("first-push-race", func(t *testing.T) {
		e := newWorkflowEnv(t, true, forLeads, actPush)
		e.ceiling(domain.MergeCeilingLead)
		e.head = e.base
		other := e.other("other", e.base)
		s := e.vector("first-push-race")[1]
		s.Expect.Response = json.RawMessage(strings.ReplaceAll(string(s.Expect.Response), strings.Repeat("4", 40), other))
		// They are first after Combine saw that there is no branch.
		e.beforeGit = func(_ context.Context, args []string) {
			if args[0] == "push" {
				e.push(other, "main")
			}
		}
		e.step(s)
		e.wantRemote("main", other)
	})
	t.Run("upstream-only-no-merge-or-trunk-push", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingUpstream)
		e.forgePR()
		s := e.vector("upstream-only-no-merge-or-trunk-push")
		e.step(s[0])
		e.step(s[2])
		e.wantRemote("main", e.base)
		if len(e.forge.PRMerges(forgeOrbit, 8)) != 0 {
			t.Error("it was merged")
		}
	})
	t.Run("publication-revoked-sync-stays", func(t *testing.T) {
		e := leadsWorkflow(t)
		s := e.vector("publication-revoked-sync-stays")
		// The answer of a push is lost, and so is every later look.
		e.beforeGit = func(ctx context.Context, args []string) {
			if args[0] == "push" {
				e.remote += ".gone"
			}
		}
		req := e.publishRequest()
		req.IdempotencyKey = "k-sent"
		wantRefusal(t, e.act("publish-branch", req), 409, codeLost)
		skip := []string{"allowed_actions", "target", "revision", "expires_at", "created_at", "project_id"}
		e.step(s[2], skip...)
		after := e.stored(e.grant.ID)
		if after.State != domain.GrantActive || !slices.Equal(after.Actions, []domain.ForgeGrantAction{domain.GrantSync}) || after.Revision != e.grant.Revision+1 {
			t.Errorf("grant = %+v", after)
		}
		e.later.Store(int64(3 * time.Minute))
		e.step(s[3], skip...)
		if now := e.stored(e.grant.ID); now.Revision != after.Revision {
			t.Errorf("the grant changed twice: %d, %d", after.Revision, now.Revision)
		}
		e.remote, e.beforeGit = strings.TrimSuffix(e.remote, ".gone"), nil
		e.step(s[5])
		notPushed(e)
	})

	// Merges.
	t.Run("merge-human-only-ceiling", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingLead)
		e.ceiling(domain.MergeCeilingHuman)
		e.step(e.vector("merge-human-only-ceiling")[1]) // step 0 is in TestMergePolicyContractVectors
		e.wantNotMerged()
	})
	t.Run("merge-human-only-background-lead", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingLead)
		e.ceiling(domain.MergeCeilingHuman)
		e.step(e.vector("merge-human-only-background-lead")[1])
		e.wantNotMerged()
	})
	t.Run("merge-human-only-direct", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.onlyHere()
		e.ceiling(domain.MergeCeilingLead)
		e.ceiling(domain.MergeCeilingHuman)
		s := e.vector("merge-human-only-direct")[0]
		got := answered[combinev1.WorkflowMergeResponse](t, e.step(s, "merge_sha"), 200)
		if got.GetMergeSha() == "" || got.GetMergeSha() != e.at(e.here(), "main") {
			t.Errorf("merged as %s, main is %s", got.GetMergeSha(), e.at(e.here(), "main"))
		}
		pr, err := e.st.GetPullRequestByNumber(t.Context(), e.repo.ID, e.pr)
		if err != nil || pr.Status != domain.PullRequestStatusMerged || pr.HeadSHA != e.head || pr.BaseSHA != e.base {
			t.Errorf("pull request = %+v, %v", pr, err)
		}
		if !slices.ContainsFunc(e.audits(), func(a *domain.DelegationAudit) bool {
			return a.ActorSubject == "person-1" && a.ActorKind == domain.PrincipalUser && a.Operation == domain.CapDelegateWorkflowMerge && a.Result == domain.DelegationAllowed
		}) {
			t.Error("no audit of the merge as person-1")
		}
	})
	t.Run("merge-policy-is-no-grant", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingLead)
		e.policy(teamRule, delegationRule("service-flow", "team-a"))
		e.step(e.vector("merge-policy-is-no-grant")[0])
		e.wantNotMerged()
	})
	t.Run("merge-retry-changed-head", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.onlyHere()
		e.ceiling(domain.MergeCeilingLead)
		e.ceiling(domain.MergeCeilingHuman)
		s := e.vector("merge-retry-changed-head")[1]
		// The server stopped after it noted that it merges now.
		e.stop()
		e.actions.Close()
		w := e.send("service-flow", "/workflow-actions/merge", s.Request)
		a, err := e.st.GetWorkflowAction(t.Context(), answered[combinev1.WorkflowMergeResponse](t, w, 200).GetOperation().GetOperationId())
		if err != nil {
			t.Fatal(err)
		}
		a.State, a.SentAt, a.BaseSHA = domain.WorkflowActionRunning, time.Now(), e.base
		if err := e.st.SaveWorkflowAction(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		other := e.other("wi-1-change", e.head)
		s.Expect.Response = json.RawMessage(strings.ReplaceAll(string(s.Expect.Response), strings.Repeat("2", 40), other))
		e.router = NewRouter(workflow.WithContext(e.routerCtx, e.start(e.routerCtx, e.provisioningEnv, e.grantWorld)), e.routerAuth)
		e.step(s)
		e.wantNotMerged()
	})
	t.Run("merge-policy-stale-revision", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingLead)
		e.ceiling(domain.MergeCeilingHuman)
		e.step(e.vector("merge-policy-stale-revision")[1])
		e.wantNotMerged()
	})
	t.Run("merge-grant-no-way-around-human-only", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingLead)
		e.ceiling(domain.MergeCeilingHuman)
		e.forgePR()
		e.step(e.vector("merge-grant-no-way-around-human-only")[0])
		if len(e.forge.PRMerges(forgeOrbit, 8)) != 0 {
			t.Error("it was merged")
		}
	})
	t.Run("merge-forge-needs-grant", func(t *testing.T) {
		e := newWorkflowEnv(t, false, forLeads, actSync, actPush)
		e.ceiling(domain.MergeCeilingLead)
		e.forgePR()
		s := e.vector("merge-forge-needs-grant")
		e.step(s[0])
		e.step(s[1])
		if len(e.forge.PRMerges(forgeOrbit, 8)) != 0 {
			t.Error("it was merged")
		}
	})
}

func TestWorkflowPublish(t *testing.T) {
	t.Run("requests", func(t *testing.T) {
		e := leadsWorkflow(t)
		for name, c := range map[string]struct {
			change func(*combinev1.PublishForkBranchRequest)
			status int
			code   commonv1.ProvisioningErrorCode
		}{
			"no key":                  {func(r *combinev1.PublishForkBranchRequest) { r.IdempotencyKey = "" }, 400, codeInvalid},
			"a short commit":          {func(r *combinev1.PublishForkBranchRequest) { r.Context.Target.ExpectedHeadSha = e.head[:12] }, 400, codeInvalid},
			"a branch like an option": {func(r *combinev1.PublishForkBranchRequest) { r.Context.Target.BaseRef = "--mirror" }, 400, codeInvalid},
			"a refspec":               {func(r *combinev1.PublishForkBranchRequest) { r.Context.Target.BaseRef = "a:b" }, 400, codeInvalid},
			"first with a lease": {func(r *combinev1.PublishForkBranchRequest) {
				r.CreateDefaultBranch, r.ExpectedRemoteSha = true, &e.base
			}, 400, codeInvalid},
			"no policy revision":    {func(r *combinev1.PublishForkBranchRequest) { r.Context.PolicyRevision = 0 }, 400, codeInvalid},
			"an unknown repository": {func(r *combinev1.PublishForkBranchRequest) { r.RepoId = "999" }, 403, codeDenied},
			"an agent, no Lead":     {func(r *combinev1.PublishForkBranchRequest) { r.Context.ActorSubject = "agent-1" }, 403, codeDenied},
			"another provider":      {func(r *combinev1.PublishForkBranchRequest) { r.Context.Target.Provider = "gitlab" }, 403, codeConsent},
			"another repository":    {func(r *combinev1.PublishForkBranchRequest) { r.Context.Target.RepoId = "other" }, 403, codeConsent},
			"the default branch":    {func(r *combinev1.PublishForkBranchRequest) { r.Context.Target.BaseRef = "main" }, 403, codePolicy},
			"a commit that isn't on the branch": {func(r *combinev1.PublishForkBranchRequest) {
				r.Context.Target.ExpectedHeadSha = strings.Repeat("7", 40)
			}, 409, codeHeadChanged},
			"another place on the forge": {func(r *combinev1.PublishForkBranchRequest) { r.ExpectedRemoteSha = &e.base }, 409, codeHeadChanged},
		} {
			req := e.publishRequest()
			req.IdempotencyKey = name
			c.change(req)
			t.Run(name, func(t *testing.T) { wantRefusal(t, e.act("publish-branch", req), c.status, c.code) })
		}
		e.wantRemote("wi-1-change", "")
		for _, caller := range []string{"service-other", "person-1", "root"} {
			wantRefusal(t, e.postAs(caller, "/workflow-actions/publish-branch", e.publishRequest()), 403, codeDenied)
		}
		// What was refused before anything was stored doesn't use a key up.
		answered[combinev1.PublishForkBranchResponse](t, e.act("publish-branch", e.publishRequest()), 200)
		other := e.publishRequest()
		other.SourceBranch = "main"
		wantRefusal(t, e.act("publish-branch", other), 409, codeConflict)
	})
	t.Run("only a person may merge", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingHuman)
		answered[combinev1.PublishForkBranchResponse](t, e.act("publish-branch", e.publishRequest()), 200)
		// Nobody publishes to the default branch of the forge, whatever its name is.
		e.push(e.base, "trunk")
		e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) { r.DefaultBranch = "trunk" })
		person := e.mergeRequest(false, 1).GetContext()
		for _, by := range []*commonv1.WorkflowActionContext{e.publishRequest().GetContext(), person} {
			req := e.publishRequest()
			req.IdempotencyKey, req.Context.Target.BaseRef = "k-"+by.ActorSubject, "trunk"
			req.Context.ActorIssuer, req.Context.ActorSubject, req.Context.ActorKind = by.ActorIssuer, by.ActorSubject, by.ActorKind
			wantRefusal(t, e.act("publish-branch", req), 403, codePolicy)
		}
		e.wantRemote("trunk", e.base)
	})
	t.Run("the upstream decides", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.ceiling(domain.MergeCeilingUpstream)
		wantRefusal(t, e.act("publish-branch", e.publishRequest()), 403, codePolicy)
		e.wantRemote("wi-1-change", "")
	})
	t.Run("exactly the reviewed commit, and only forward", func(t *testing.T) {
		e := leadsWorkflow(t)
		req := e.publishRequest()
		req.Context.Target.ExpectedHeadSha = e.first
		answered[combinev1.PublishForkBranchResponse](t, e.act("publish-branch", req), 200)
		e.wantRemote("wi-1-change", e.first)
		next := e.publishRequest()
		next.IdempotencyKey, next.ExpectedRemoteSha = "k-2", &e.first
		answered[combinev1.PublishForkBranchResponse](t, e.act("publish-branch", next), 200)
		e.wantRemote("wi-1-change", e.head)
		// Back again would lose a commit.
		req.IdempotencyKey, req.ExpectedRemoteSha = "k-3", &e.head
		wantRefusal(t, e.act("publish-branch", req), 409, codeHeadChanged)
		e.wantRemote("wi-1-change", e.head)
	})
	t.Run("a lost answer", func(t *testing.T) {
		e := leadsWorkflow(t)
		remote := e.remote
		e.beforeGit = func(_ context.Context, args []string) {
			if args[0] == "push" {
				e.remote = "/nonexistent"
			}
		}
		wantRefusal(t, e.act("publish-branch", e.publishRequest()), 409, codeLost)
		e.beforeGit = nil
		// Still nobody knows, so nothing is pushed.
		e.remote = remote
		wantRefusal(t, e.act("publish-branch", e.publishRequest()), 409, codeLost)
		e.wantRemote("wi-1-change", "")
		// It did not happen, so the same key does it now.
		e.later.Store(int64(3 * time.Minute))
		wantRefusal(t, e.act("publish-branch", e.publishRequest()), 503, codeUnavailable)
		answered[combinev1.PublishForkBranchResponse](t, e.act("publish-branch", e.publishRequest()), 200)
		e.wantRemote("wi-1-change", e.head)
	})
}

func TestWorkflowStatus(t *testing.T) {
	e := leadsWorkflow(t)
	req := e.publishRequest()
	id := answered[combinev1.PublishForkBranchResponse](t, e.act("publish-branch", req), 200).GetOperation().GetOperationId()
	if got := e.status(req.GetContext(), id); got.GetBranch().GetCommitSha() != e.head || got.GetOperation().GetState() != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED {
		t.Errorf("status = %v", got)
	}
	for name, change := range map[string]func(*combinev1.GetForgeOperationRequest){
		"unknown":           func(r *combinev1.GetForgeOperationRequest) { r.OperationId = "nope" },
		"another actor":     func(r *combinev1.GetForgeOperationRequest) { r.Context.ActorSubject = "agent-1" },
		"another work item": func(r *combinev1.GetForgeOperationRequest) { r.Context.WorkItemId = "wi-2" },
	} {
		ask := &combinev1.GetForgeOperationRequest{Context: proto.Clone(req.GetContext()).(*commonv1.WorkflowActionContext), OperationId: id}
		change(ask)
		t.Run(name, func(t *testing.T) {
			wantRefusal(t, e.act("operations/"+ask.OperationId+"/status", ask), 403, codeDenied)
		})
	}
}

func TestWorkflowPullRequests(t *testing.T) {
	e := leadsWorkflow(t)
	e.push(e.head, "wi-1-change")
	bad := e.prRequest()
	bad.Content.Body += " See the internal log."
	wantRefusal(t, e.act("upstream-pull-requests", bad), 400, codeInvalid)
	opened := answered[combinev1.CreateUpstreamPullRequestResponse](t, e.act("upstream-pull-requests", e.prRequest()), 200).GetPullRequest()
	second := e.prRequest()
	second.IdempotencyKey = "k-second"
	wantRefusal(t, e.act("upstream-pull-requests", second), 409, codeNameTaken)

	update := &combinev1.UpdateUpstreamPullRequestRequest{
		Context: e.prRequest().GetContext(), IdempotencyKey: "k-up", RepoId: repoID(e.repo), PublishGrantId: e.grant.ID, ExpectedGrantRevision: e.grant.Revision,
		Content: &combinev1.UpstreamPullRequestContent{Title: "T", Body: "B", ContentSha256: "9e3e8c9e0b5b7a1e"},
	}
	wantRefusal(t, e.act("upstream-pull-requests/update", update), 400, codeInvalid)
	update.Content = e.prRequest().GetContent()
	update.Context.Target.PrNumber = proto.Int64(opened.GetPrNumber())
	if err := e.forgeText(opened.GetPrNumber(), "Edited", "by somebody"); err != nil {
		t.Fatal(err)
	}
	got := answered[combinev1.UpdateUpstreamPullRequestResponse](t, e.act("upstream-pull-requests/update", update), 200)
	if pr := e.forge.PR(forgeOrbit, int(opened.GetPrNumber())); pr.Title != "Fix the parser" || got.GetPullRequest().GetPrNumber() != opened.GetPrNumber() {
		t.Errorf("pull request = %+v, answer %v", pr, got)
	}
	// Not the pull request of somebody else.
	e.forge.PutPR(forgeOrbit, domain.ForgePR{Number: 90, State: "open", Author: "stranger", SourceBranch: "x", TargetBranch: "main", HeadSHA: e.head, HeadRepo: "acme/orbit"})
	update.IdempotencyKey, update.Context.Target.PrNumber = "k-up-2", proto.Int64(90)
	wantRefusal(t, e.act("upstream-pull-requests/update", update), 403, codeConsent)
}

func (e *workflowEnv) forgeText(number int64, title, body string) error {
	pr := e.forge.PR(forgeOrbit, int(number))
	pr.Title, pr.Body = title, body
	e.forge.PutPR(forgeOrbit, *pr)
	return nil
}

func TestWorkflowForgeMerge(t *testing.T) {
	newEnv := func(t *testing.T) (*workflowEnv, *combinev1.WorkflowMergeRequest) {
		e := leadsWorkflow(t)
		rev := e.ceiling(domain.MergeCeilingLead)
		e.forgePR()
		e.reviewUpstream("reviewer", true, e.head)
		return e, e.mergeRequest(true, rev)
	}
	merges := func(e *workflowEnv) int { return len(e.forge.PRMerges(forgeOrbit, 8)) }
	required := []string{"test"}
	rules := []domain.ForgeBranchRule{{Name: "main", Targets: []string{domain.ForgeTargetDefaultBranch}, RequiredStatusChecks: &required}}

	t.Run("a Lead merges, and the pull request here follows", func(t *testing.T) {
		e, req := newEnv(t)
		got := answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200)
		if got.GetMergeSha() == "" || got.GetAlreadyMerged() || merges(e) != 1 || e.forge.PRMerges(forgeOrbit, 8)[0].HeadSHA != e.head {
			t.Errorf("answer = %v, merges %+v", got, e.forge.PRMerges(forgeOrbit, 8))
		}
		req.IdempotencyKey = "k-again"
		if again := answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200); !again.GetAlreadyMerged() || merges(e) != 1 {
			t.Errorf("merged before = %v", again)
		}
	})
	t.Run("required checks", func(t *testing.T) {
		e, req := newEnv(t)
		e.forge.Put(forgeOrbit, domain.ForgeRepoSettings{}, rules)
		e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) {
			r.ID, r.Visibility, r.CanPush, r.DefaultBranch = e.grant.ForgeRepoID, e.grant.Visibility, true, "main"
		})
		e.forgePR()
		e.reviewUpstream("reviewer", true, e.head)
		for _, state := range []string{"", domain.ForgeCheckPending, domain.ForgeCheckFailure} {
			if state != "" {
				e.forge.PutChecks(forgeOrbit, e.head, []domain.ForgeCheck{{Name: "test", State: state}})
			}
			w := e.act("merge", req)
			wantRefusal(t, w, 403, codePolicy)
			if !strings.Contains(w.Body.String(), "required check test") {
				t.Errorf("state %q: %s", state, w.Body)
			}
		}
		if merges(e) != 0 {
			t.Error("it was merged")
		}
		e.forge.PutChecks(forgeOrbit, e.head, []domain.ForgeCheck{{Name: "test", State: domain.ForgeCheckSuccess}})
		// The refusal could go away, so the same key works.
		answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200)
	})
	t.Run("required checks of the branch protection, without any rules", func(t *testing.T) {
		e, req := newEnv(t)
		e.forge.ProtectBranch(forgeOrbit, "main", "legacy")
		unrelated := domain.ForgeCheck{Name: "unrelated", State: domain.ForgeCheckSuccess}
		for _, checks := range [][]domain.ForgeCheck{{unrelated}, {unrelated, {Name: "legacy", State: domain.ForgeCheckFailure}}} {
			e.forge.PutChecks(forgeOrbit, e.head, checks)
			w := e.act("merge", req)
			wantRefusal(t, w, 403, codePolicy)
			if !strings.Contains(w.Body.String(), "required check legacy") {
				t.Errorf("checks %v: %s", checks, w.Body)
			}
		}
		if merges(e) != 0 {
			t.Error("it was merged")
		}
		e.forge.PutChecks(forgeOrbit, e.head, []domain.ForgeCheck{{Name: "legacy", State: domain.ForgeCheckSuccess}})
		answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200)
	})
	t.Run("the branch protection can't be read", func(t *testing.T) {
		e, req := newEnv(t)
		e.forge.PutChecks(forgeOrbit, e.head, []domain.ForgeCheck{{Name: "unrelated", State: domain.ForgeCheckSuccess}})
		e.forge.SetProtectionError(forgeOrbit, domain.ErrForgeAccessDenied)
		w := e.act("merge", req)
		wantRefusal(t, w, 403, codePolicy)
		if !strings.Contains(w.Body.String(), "can't read which checks") || merges(e) != 0 {
			t.Errorf("answer = %s, merges %d", w.Body, merges(e))
		}
	})
	t.Run("a review asks for changes", func(t *testing.T) {
		e, req := newEnv(t)
		e.reviewUpstream("x", false, e.head)
		wantRefusal(t, e.act("merge", req), 403, codePolicy)
		if merges(e) != 0 {
			t.Error("it was merged")
		}
	})
	t.Run("the rules of the forge can't be read", func(t *testing.T) {
		e, req := newEnv(t)
		e.forge.PutChecks(forgeOrbit, e.head, []domain.ForgeCheck{{Name: "unrelated", State: domain.ForgeCheckSuccess}})
		partly := []domain.ForgeBranchRule{{Name: "main", Targets: []string{"main"}, Unknown: []string{domain.ForgeRuleRequiredStatusChecks}}}
		e.forge.Put(forgeOrbit, domain.ForgeRepoSettings{}, partly)
		e.forge.Change(forgeOrbit, func(r *domain.ForgeRepoInfo) {
			r.ID, r.Visibility, r.CanPush, r.DefaultBranch = e.grant.ForgeRepoID, e.grant.Visibility, true, "main"
		})
		e.forgePR()
		e.reviewUpstream("reviewer", true, e.head)
		w := e.act("merge", req)
		wantRefusal(t, w, 403, codePolicy)
		if !strings.Contains(w.Body.String(), "can't read which checks") {
			t.Errorf("answer = %s", w.Body)
		}
		if merges(e) != 0 {
			t.Error("it was merged")
		}
	})
	t.Run("another target", func(t *testing.T) {
		e, req := newEnv(t)
		req.Context.Target.BaseRef = "release"
		wantRefusal(t, e.act("merge", req), 409, codeConfirm)
	})
	t.Run("a lost answer", func(t *testing.T) {
		e, req := newEnv(t)
		e.forge.SetPRMergeHook(forgeOrbit, func(pr *domain.ForgePR) error {
			pr.Merged, pr.State, pr.MergeSHA = true, domain.ForgePRStateClosed, strings.Repeat("3", 40)
			return errors.New("connection reset")
		})
		if got := answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200); got.GetMergeSha() != strings.Repeat("3", 40) || got.GetAlreadyMerged() {
			t.Errorf("answer = %v", got)
		}
	})
	t.Run("it was lost, and then the head moved", func(t *testing.T) {
		e, req := newEnv(t)
		e.forge.SetPRMergeHook(forgeOrbit, func(*domain.ForgePR) error { return errors.New("connection reset") })
		wantRefusal(t, e.act("merge", req), 409, codeLost)
		e.push(e.other("other", e.head), "wi-1-change")
		e.forge.SetPRMergeHook(forgeOrbit, nil)
		wantRefusal(t, e.act("merge", req), 409, codeHeadChanged)
		if merges(e) != 0 {
			t.Error("it was merged")
		}
	})
}

// reviewUpstream is a review of pull request 8 on the forge by somebody who may write there.
func (e *workflowEnv) reviewUpstream(by string, approved bool, commit string) {
	state := domain.ForgePRReviewApproved
	if !approved {
		state = domain.ForgePRReviewChangesRequested
	}
	e.forge.PutPRReview(forgeOrbit, 8, domain.ForgePRReview{Author: by, State: state, HeadSHA: commit, Trusted: true})
}

// reviewHere is a review of the pull request in Combine.
func (e *workflowEnv) reviewHere(by string, approved bool, commit string) {
	e.t.Helper()
	if _, err := e.st.UpsertIdentity(e.t.Context(), by, by, by, "agent"); err != nil {
		e.t.Fatal(err)
	}
	pr, err := e.st.GetPullRequestByNumber(e.t.Context(), e.repo.ID, e.pr)
	if err != nil {
		e.t.Fatal(err)
	}
	state := domain.ReviewStateApproved
	if !approved {
		state = domain.ReviewStateChangesRequested
	}
	if err := e.st.CreateReview(e.t.Context(), &domain.PullRequestReview{PRID: pr.ID, AuthorID: by, State: state, HeadSHA: commit}); err != nil {
		e.t.Fatal(err)
	}
}

// expected_head_sha is no review. With "Lead approves", a merge needs a recorded approval
// of exactly this commit by somebody other than the author, here and on the forge.
// For a pull request on the forge, only its own reviews count.
func TestWorkflowMergeNeedsReview(t *testing.T) {
	for _, onForge := range []bool{false, true} {
		name, author := "here", "agent-1"
		if onForge {
			name, author = "on the forge", "person-one"
		}
		t.Run(name, func(t *testing.T) {
			e := leadsWorkflow(t)
			review := e.reviewHere
			if onForge {
				e.forgePR()
				review = e.reviewUpstream
			} else {
				e.onlyHere()
			}
			req := e.mergeRequest(onForge, e.ceiling(domain.MergeCeilingLead))
			lead := e.publishRequest().GetContext()
			req.Context.ActorIssuer, req.Context.ActorSubject, req.Context.ActorKind = lead.ActorIssuer, lead.ActorSubject, lead.ActorKind
			refused := func(when string) {
				t.Helper()
				w := e.act("merge", req)
				if !strings.Contains(w.Body.String(), "review") {
					t.Errorf("%s: %s", when, w.Body)
				}
				wantRefusal(t, w, 403, codePolicy)
				if len(e.forge.PRMerges(forgeOrbit, 8)) != 0 {
					t.Errorf("%s: it was merged", when)
				}
				e.wantNotMerged()
			}
			refused("nobody reviewed it")
			if onForge {
				e.reviewHere("reviewer", true, e.head)
				refused("only the pull request in Combine has a review")
			}
			review(author, true, e.head)
			refused("the author approved it")
			review("reviewer", true, e.first)
			refused("the review is of an older commit")
			review("reviewer", true, "")
			refused("the review names no commit")
			review("reviewer", true, e.head)
			review("other", false, e.head)
			refused("somebody asks for changes")
			review("other", true, e.head)
			// The same key works once the review is there.
			answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200)
		})
	}
}

// The vectors about who is a Lead: what Hive says when the work runs counts.
func TestWorkflowLeadVectors(t *testing.T) {
	leads := func(team string, ids ...string) domain.ProjectLeads {
		a := hiveTeam(team, 0, 0, "prj-1", "prj-2")
		a.Projects[0].LeadAgentIDs, a.Projects[1].LeadAgentIDs = ids, []string{"agent-1"}
		for _, id := range append(ids, "agent-1") {
			a.Members = append(a.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: id}})
		}
		return domain.NewProjectLeads([]domain.Team{a})
	}
	steps := func(e *workflowEnv, id string) (calls []contractStep) {
		for _, s := range e.vector(id) {
			if strings.Contains(s.Route, "/workflow-actions/") {
				s.Request = json.RawMessage(strings.NewReplacer("orbit-lead", "lead-1", "comet-lead", "agent-1").Replace(string(s.Request)))
				calls = append(calls, s)
			}
		}
		return calls
	}
	t.Run("lead-of-sibling-project-denied", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.leads.leads = leads("team-a", "lead-1") // agent-1 leads prj-2
		e.ceiling(domain.MergeCeilingLead)
		e.step(steps(e, "lead-of-sibling-project-denied")[0])
		e.wantNotMerged()
	})
	for id, change := range map[string]func(*testLeads){
		"lead-ends-with-project-move":    func(l *testLeads) { l.leads = leads("team-b", "lead-1") },
		"lead-ends-with-team-membership": func(l *testLeads) { l.leads = leads("team-a") },
		"lead-ends-when-disabled":        func(l *testLeads) { l.leads = leads("team-a") },
		"lead-removed-changes-etag":      func(l *testLeads) { l.leads = leads("team-a") },
		"lead-directory-unavailable":     func(l *testLeads) { l.err = domain.ErrProjectLeadsUnavailable },
	} {
		t.Run(id, func(t *testing.T) {
			e := leadsWorkflow(t)
			s := steps(e, id)
			e.stop()
			e.actions.Close() // nothing runs it now
			op := answered[combinev1.PublishForkBranchResponse](t, e.step(s[0]), 200).GetOperation().GetOperationId()
			change(e.leads)
			next := e.start(e.routerCtx, e.provisioningEnv, e.grantWorld)
			if err := next.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			next.Check(t.Context())
			for a, err := e.st.GetWorkflowAction(t.Context(), op); err != nil || a.Open(); a, err = e.st.GetWorkflowAction(t.Context(), op) {
				time.Sleep(5 * time.Millisecond)
			}
			status := s[1]
			status.Request = json.RawMessage(strings.ReplaceAll(string(status.Request), "op-push", op))
			status.Route = strings.ReplaceAll(status.Route, "op-push", op)
			e.step(status)
			e.wantRemote("wi-1-change", "")
		})
	}
	t.Run("removed right before the write", func(t *testing.T) {
		e := leadsWorkflow(t)
		e.beforeGit = func(_ context.Context, args []string) {
			if args[0] == "push" {
				t.Error("it was pushed")
			}
			e.leads.leads = leads("team-a") // while the branches of the forge are read
		}
		wantRefusal(t, e.act("publish-branch", e.publishRequest()), 403, codeConsent)
		e.wantRemote("wi-1-change", "")
	})
}

// A merge that a crash cut off is found, and not done twice.
func TestWorkflowMergeAfterCrash(t *testing.T) {
	for _, method := range []domain.MergeMethod{domain.MergeMethodMerge, domain.MergeMethodSquash, domain.MergeMethodRebase} {
		t.Run(string(method), func(t *testing.T) {
			e := leadsWorkflow(t)
			e.onlyHere()
			req := e.mergeRequest(false, e.ceiling(domain.MergeCeilingLead))
			req.MergeMethod = string(method)
			e.stop()
			e.actions.Close()
			id := answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200).GetOperation().GetOperationId()
			a, err := e.st.GetWorkflowAction(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			a.State, a.SentAt, a.BaseSHA = domain.WorkflowActionRunning, time.Now(), e.base
			if err := e.st.SaveWorkflowAction(t.Context(), a); err != nil {
				t.Fatal(err)
			}
			message := "Merge pull request #" + int64String(e.pr) + " from wi-1-change\n\nFix"
			merged, err := e.be.MergePullRequest(domain.WithCaller(t.Context(), domain.Caller{
				Subject: "lead-1", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "lead-1"},
			}), "orbit", "wi-1-change", "main", e.head, method, message)
			if err != nil {
				t.Fatal(err)
			}
			e.router = NewRouter(workflow.WithContext(e.routerCtx, e.start(e.routerCtx, e.provisioningEnv, e.grantWorld)), e.routerAuth)
			got := answered[combinev1.WorkflowMergeResponse](t, e.act("merge", req), 200)
			if got.GetMergeSha() != merged.MergeCommit || e.at(e.here(), "main") != merged.MergeCommit {
				t.Errorf("merge = %s, main %s, want %s once", got.GetMergeSha(), e.at(e.here(), "main"), merged.MergeCommit)
			}
		})
	}
}

func TestRevokePublication(t *testing.T) {
	e := leadsWorkflow(t)
	req := &combinev1.RevokeForgePublicationRequest{
		ActorIssuer: vectorIssuer, ActorSubject: "person-1", TeamId: "team-a", InstanceId: "ins-1", IdempotencyKey: "k", RepoId: repoID(e.repo), ForgeGrantId: e.grant.ID,
	}
	for name, c := range map[string]struct {
		change func(*combinev1.RevokeForgePublicationRequest)
		status int
		code   commonv1.ProvisioningErrorCode
	}{
		"no instance":        {func(r *combinev1.RevokeForgePublicationRequest) { r.InstanceId = "" }, 400, codeInvalid},
		"another issuer":     {func(r *combinev1.RevokeForgePublicationRequest) { r.ActorIssuer = "https://other.example.test" }, 403, codeDenied},
		"another team":       {func(r *combinev1.RevokeForgePublicationRequest) { r.TeamId = "team-b" }, 403, codeDenied},
		"another repository": {func(r *combinev1.RevokeForgePublicationRequest) { r.RepoId = "999" }, 403, codeDenied},
		"no such grant":      {func(r *combinev1.RevokeForgePublicationRequest) { r.ForgeGrantId = "x" }, 403, codeDenied},
	} {
		r := proto.Clone(req).(*combinev1.RevokeForgePublicationRequest)
		c.change(r)
		t.Run(name, func(t *testing.T) { wantRefusal(t, e.act("revoke-publication", r), c.status, c.code) })
	}
	wantRefusal(t, e.postAs("service-other", "/workflow-actions/revoke-publication", req), 403, codeDenied)

	// It counts although the person has left since.
	team := e.teams[0]
	team.Members = slices.DeleteFunc(slices.Clone(team.Members), func(m domain.TeamMember) bool { return m.ID == "person-1" })
	e.setTeams(team, e.teams[1])
	got := answered[combinev1.RevokeForgePublicationResponse](t, e.act("revoke-publication", req), 200)
	if got.GetState() != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED || !slices.Equal(got.GetGrant().GetAllowedActions(), []combinev1.ForgeGrantAction{actSync}) {
		t.Errorf("answer = %v", got)
	}
	req.InstanceId = "ins-2"
	wantRefusal(t, e.act("revoke-publication", req), 409, codeConflict)

	// Without anything left, the grant ends.
	e = newWorkflowEnv(t, false, combinev1.ForgeGrantEligibility_FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS, actPush)
	req.RepoId, req.ForgeGrantId = repoID(e.repo), e.grant.ID
	for range 2 {
		if got := answered[combinev1.RevokeForgePublicationResponse](t, e.act("revoke-publication", req), 200); got.GetState() != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED || got.GetGrant().GetState() != grantRevoked {
			t.Errorf("answer = %v", got)
		}
	}
	e.wantEnded(e.grant.ID, domain.GrantRevoked)
}

// Calls at the same time with one key do one thing, and with two keys not the same twice.
func TestWorkflowActionsAtOnce(t *testing.T) {
	e := leadsWorkflow(t)
	e.push(e.head, "wi-1-change")
	const calls = 6
	answers := make(chan *httptest.ResponseRecorder, calls)
	for i := range calls {
		req := e.prRequest()
		if i%2 == 1 {
			req.IdempotencyKey = "k-other"
		}
		go func() { answers <- e.act("upstream-pull-requests", req) }()
	}
	var opened int
	for range calls {
		w := <-answers
		if w.Code == 200 {
			opened++
			continue
		}
		wantRefusal(t, w, 409, codeNameTaken)
	}
	if n := e.forge.PRCount(forgeOrbit); n != 1 || opened != calls/2 {
		t.Errorf("%d pull requests, %d calls say that they opened it", n, opened)
	}
}
