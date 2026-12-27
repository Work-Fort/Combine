package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/provisioning"
	"github.com/Work-Fort/Combine/internal/app/workflow"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/tests/gitsource"
)

const (
	codeMergeDenied = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED
	upstreamOnly    = commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY
)

func forkRequest(origin, upstream, fork string) *combinev1.CreateForgeGrantRequest {
	req := newRepoGrant()
	req.Target = &combinev1.CreateForgeGrantRequest_Fork{Fork: &combinev1.ForkForgeTarget{UpstreamUrl: origin + "/" + upstream, ForkUrl: origin + "/" + fork}}
	req.AllowedActions = []combinev1.ForgeGrantAction{actSync, actPush, actPR}
	return req
}

// putFork puts gh-900 and its fork gh-901 on the forge.
func putFork(f *fake.Forge, host, name string) (upstream, fork domain.ForgeRepoRef) {
	upstream, fork = domain.ForgeRepoRef{Host: host, Owner: "acme", Name: name}, domain.ForgeRepoRef{Host: host, Owner: "person-one", Name: name}
	main := "main"
	for ref, id := range map[domain.ForgeRepoRef]string{upstream: "gh-900", fork: "gh-901"} {
		f.Put(ref, domain.ForgeRepoSettings{DefaultBranch: &main}, nil)
		f.SetID(ref, id)
	}
	f.Change(upstream, func(r *domain.ForgeRepoInfo) { r.CanPush = false })
	f.Change(fork, func(r *domain.ForgeRepoInfo) { r.ForkOf = []string{"gh-900"} })
	return upstream, fork
}

func TestForkGrant(t *testing.T) {
	const origin = "https://git.example.test"
	setup := func(t *testing.T) (e *grantEnv, upstream, fork domain.ForgeRepoRef) {
		e = newGrantEnv(t)
		upstream, fork = putFork(e.forge, "git.example.test", "orbit")
		return e, upstream, fork
	}
	t.Run("grant-fork-verified", func(t *testing.T) {
		e, _, _ := setup(t)
		s := contractVector(t, "grant-fork-verified")[0]
		var req combinev1.CreateForgeGrantRequest
		if err := wire.Unmarshal(s.Request, &req); err != nil {
			t.Fatal(err)
		}
		w := e.answer(e.postAs("person-1", "/forge-grants", &req))
		wantVector(t, s, w, "grant_id", "pending_until", "allowed_actions")
		g := answered[combinev1.CreateForgeGrantResponse](t, w, 201).GetGrant()
		if got := g.GetAllowedActions(); !slices.Equal(got, req.GetAllowedActions()) {
			t.Errorf("actions = %v", got)
		}
		if got := e.forge.Readers("gh-900"); len(got) == 0 || slices.ContainsFunc(got, func(token string) bool { return token != "" }) {
			t.Errorf("the upstream was read %d times, not always without a credential", len(got))
		}
	})
	for name, c := range map[string]struct {
		change func(e *grantEnv, upstream, fork domain.ForgeRepoRef)
		req    func(*combinev1.CreateForgeGrantRequest)
		status int
		code   commonv1.ProvisioningErrorCode
	}{
		// The names look right, but only the forge says what is a fork.
		"not a fork": {change: func(e *grantEnv, _, fork domain.ForgeRepoRef) {
			e.forge.Change(fork, func(r *domain.ForgeRepoInfo) { r.ForkOf = nil })
		}, status: 403, code: codeConsent},
		"a fork of another one": {change: func(e *grantEnv, _, fork domain.ForgeRepoRef) {
			e.forge.Change(fork, func(r *domain.ForgeRepoInfo) { r.ForkOf = []string{"gh-1"} })
		}, status: 403, code: codeConsent},
		"no right to push": {change: func(e *grantEnv, _, fork domain.ForgeRepoRef) {
			e.forge.Change(fork, func(r *domain.ForgeRepoInfo) { r.CanPush = false })
		}, status: 403, code: codeConsent},
		"merging":        {req: func(r *combinev1.CreateForgeGrantRequest) { r.AllowedActions = append(r.AllowedActions, actMerge) }, status: 400, code: codeInvalid},
		"the same twice": {req: func(r *combinev1.CreateForgeGrantRequest) { r.GetFork().UpstreamUrl = r.GetFork().ForkUrl }, status: 400, code: codeInvalid},
		"another forge": {req: func(r *combinev1.CreateForgeGrantRequest) {
			r.GetFork().UpstreamUrl = "https://else.example.test/acme/orbit"
		}, status: 400, code: codeInvalid},
		"without the fork": {req: func(r *combinev1.CreateForgeGrantRequest) { r.GetFork().ForkUrl = "" }, status: 400, code: codeInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			e, upstream, fork := setup(t)
			req := forkRequest(origin, "acme/orbit", "person-one/orbit")
			if c.change != nil {
				c.change(e, upstream, fork)
			}
			if c.req != nil {
				c.req(req)
			}
			wantRefusal(t, e.answer(e.postAs("person-1", "/forge-grants", req)), c.status, c.code)
		})
	}
	t.Run("a private upstream is read with the token", func(t *testing.T) {
		e, upstream, _ := setup(t)
		e.forge.Change(upstream, func(r *domain.ForgeRepoInfo) { r.Visibility = domain.ForgePrivate })
		target := e.give(forkRequest(origin, "acme/orbit", "person-one/orbit")).GetTarget()
		if target.GetUpstreamVisibility() != combinev1.RepoVisibility_REPO_VISIBILITY_PRIVATE || !target.GetForkVerified() {
			t.Errorf("target = %v", target)
		}
		if got := e.forge.Readers("gh-900"); !slices.Equal(got, []string{personToken}) {
			t.Errorf("read %d times", len(got))
		}
	})
}

// contributionEnv has the repository orbit, imported from acme/app (gh-900) to contribute
// to it through person-one/app (gh-901).
type contributionEnv struct {
	*importEnv
	*grantWorld
	upstream, fork       domain.ForgeRepoRef
	upstreamGit, forkGit string
	repo                 *domain.Repo
	grant                *domain.ForgeGrant
	base, head           string
	pr                   int64
	poller               *backend.UpstreamPoller
}

func (e *contributionEnv) git(dir string, args ...string) string {
	e.importEnv.t.Helper()
	return gitsource.Git(e.importEnv.t, "", append([]string{"--git-dir", dir}, args...)...)
}

func (e *contributionEnv) tip(dir, branch string) string {
	return e.git(dir, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
}

// commitTo adds a commit to a branch in dir.
func (e *contributionEnv) commitTo(dir, branch, from, file string) string {
	e.importEnv.t.Helper()
	gitsource.Git(e.importEnv.t, "commit refs/heads/"+branch+"\ncommitter T <t@example.test> 1700000005 +0000\ndata "+
		"1\n"+file+"\nfrom "+from+"\nM 100644 inline "+file+"\ndata 2\nx\n\n", "--git-dir", dir, "fast-import", "--quiet", "--force")
	return e.tip(dir, branch)
}

func newContributionWorld(t *testing.T) *contributionEnv {
	t.Helper()
	src := gitsource.New(t)
	g := newGrantWorld(t, src.URL)
	g.ca = src.CAFile
	e := &contributionEnv{grantWorld: g, upstreamGit: filepath.Join(src.Dir, "acme/app.git"), forkGit: filepath.Join(src.Dir, "person-one/app.git")}
	gitsource.Git(t, "", "--git-dir", e.upstreamGit, "branch", "main", "trunk")
	gitsource.Git(t, "", "--git-dir", e.upstreamGit, "symbolic-ref", "HEAD", "refs/heads/main")
	gitsource.Git(t, "", "clone", "-q", "--bare", e.upstreamGit, e.forkGit)
	g.remotes = map[string]string{"person-one/app": e.forkGit, "acme/app": e.upstreamGit, "acme/renamed": e.upstreamGit, "renamed/orbit": e.upstreamGit}

	var actions *workflow.Service
	stop := func() {}
	start := func(ctx context.Context, p *provisioningEnv, _ *provisioning.Config) context.Context {
		ctx, stop = context.WithCancel(ctx)
		actions = workflow.New(ctx, workflow.Config{Store: p.st, Gate: p.gate, Grants: g.people, Backend: g.be, Wait: 10 * time.Second})
		return workflow.WithContext(ctx, actions)
	}
	e.importEnv = newImports(t, importOptions{
		src: src, adapter: fake.Adapter{Forge: g.forge}, leads: g.leads,
		more: []func(context.Context, *provisioningEnv, *provisioning.Config) context.Context{g.connect(t), start},
	})
	t.Cleanup(func() { stop(); actions.Close(); e.wantNoToken() })
	team := hiveTeam("team-a", 9, 2, "prj-1")
	team.Members = append(team.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "lead-1"}})
	team.Projects[0].LeadAgentIDs = []string{"lead-1"}
	e.setTeams(team, hiveTeam("team-b", 1, 0, "prj-of-team-b"))
	e.leads.leads = domain.NewProjectLeads([]domain.Team{team})
	e.policy(teamRule, writerRule, delegationRule("service-flow", "team-a"))
	e.upstream, e.fork = putFork(e.forge, strings.TrimPrefix(src.URL, "https://"), "app")
	e.base = e.tip(e.upstreamGit, "main")
	e.forge.SetBranchHead(e.upstream, "main", e.base)
	return e
}

func (e *contributionEnv) importRequest(grant string) *combinev1.StartImportRequest {
	req := e.request()
	req.ForgeGrantId, req.MergePolicy = grant, upstreamOnly
	req.Contribution = &combinev1.RepoContribution{Provider: "github", UpstreamRepoId: "gh-900", ForkRepoId: "gh-901", UpstreamBaseRef: "main"}
	return req
}

func (e *contributionEnv) giveFork() string {
	return e.give(forkRequest(e.src.URL, "acme/app", "person-one/app")).GetGrantId()
}

func newContribution(t *testing.T) *contributionEnv {
	t.Helper()
	e := newContributionWorld(t)
	id := e.giveFork()
	op := answered[combinev1.StartImportResponse](t, e.post("/provisioning/imports", e.importRequest(id)), 202).GetOperation().GetOperationId()
	e.untilState(op, statePublished)
	e.grant = e.stored(id)
	var err error
	if e.repo, err = e.st.GetRepoByID(t.Context(), e.grant.RepoID); err != nil {
		t.Fatal(err)
	}
	e.head = e.commitTo(e.path("orbit"), "wi-1-change", "refs/heads/main^0", "b")
	if _, err := e.st.UpsertIdentity(t.Context(), "agent-1", "agent-1", "agent-1", "agent"); err != nil {
		t.Fatal(err)
	}
	pr := &domain.PullRequest{RepoID: e.repo.ID, AuthorID: "agent-1", Title: "Fix", SourceBranch: "wi-1-change", TargetBranch: "main", Status: domain.PullRequestStatusOpen}
	if err := e.st.CreatePullRequest(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	e.pr = pr.Number
	if e.poller, err = e.be.NewUpstreamPoller(); err != nil {
		t.Fatal(err)
	}
	return e
}

// steps returns the steps of a vector about what is here.
func (e *contributionEnv) steps(id string) []contractStep {
	fill := func(raw json.RawMessage) json.RawMessage {
		s := strings.NewReplacer(`"102"`, `"`+repoID(e.repo)+`"`, `"101"`, `"`+repoID(e.repo)+`"`, "grant-1", e.grant.ID, strings.Repeat("1", 40), e.head).Replace(string(raw))
		return json.RawMessage(anyRevision.ReplaceAllString(s, `${1}"`+int64String(e.grant.Revision)+`"`))
	}
	out := contractVector(e.importEnv.t, id)
	for i := range out {
		out[i].Request, out[i].Expect.Response = fill(out[i].Request), fill(out[i].Expect.Response)
	}
	return out
}

func (e *contributionEnv) step(s contractStep, caller string) *httptest.ResponseRecorder {
	e.importEnv.t.Helper()
	w := e.answer(e.raw(caller, strings.TrimPrefix(s.Route, "POST /api/v1"), string(s.Request)))
	wantVector(e.importEnv.t, s, w, "message", "operation_id")
	return w
}

func (e *contributionEnv) publish() {
	e.importEnv.t.Helper()
	e.step(e.steps("lead-publishes-as-lead")[0], "service-flow")
	e.forge.SetBranchHead(e.fork, "wi-1-change", e.head)
}

func (e *contributionEnv) openRequest() *combinev1.CreateUpstreamPullRequestRequest {
	var req combinev1.CreateUpstreamPullRequestRequest
	if err := wire.Unmarshal(e.steps("publish-pr-lost-answer")[0].Request, &req); err != nil {
		e.importEnv.t.Fatal(err)
	}
	req.Context.Target.RepoId, req.HeadRepoId = "gh-900", "gh-901"
	return &req
}

func (e *contributionEnv) open() *combinev1.UpstreamPullRequestRef {
	e.importEnv.t.Helper()
	e.publish()
	e.forge.PutPR(e.upstream, domain.ForgePR{Number: 41, State: domain.ForgePRStateOpen, SourceBranch: "wi-1-change", TargetBranch: "main", HeadRepo: "stranger/app", HeadSHA: e.head})
	return answered[combinev1.CreateUpstreamPullRequestResponse](e.importEnv.t, e.answer(e.post("/workflow-actions/upstream-pull-requests", e.openRequest())), 200).GetPullRequest()
}

func (e *contributionEnv) contribution() *combinev1.RepoContribution {
	e.importEnv.t.Helper()
	req := httptest.NewRequestWithContext(e.importEnv.t.Context(), "GET", "/api/v1/provisioning/repos/"+repoID(e.repo)+"/contribution", nil)
	req.Header.Set("Authorization", "Bearer person-1")
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return answered[combinev1.RepoContribution](e.importEnv.t, w, 200)
}

// confirm gives access again, to an upstream with this name now.
func (e *contributionEnv) confirm(upstream string) {
	e.importEnv.t.Helper()
	req := forkRequest(e.src.URL, upstream, "person-one/app")
	req.IdempotencyKey, req.ProjectId, req.RepoId = "k-again", "prj-1", repoID(e.repo)
	e.grant = e.stored(e.give(req).GetGrantId())
}

func (e *contributionEnv) unchanged() {
	e.importEnv.t.Helper()
	if e.tip(e.upstreamGit, "main") != e.base || e.tip(e.forkGit, "main") != e.base || e.tip(e.forkGit, "wi-1-change") != "" || e.tip(e.upstreamGit, "wi-1-change") != "" {
		e.importEnv.t.Error("something was pushed")
	}
}

func (e *contributionEnv) local() *domain.PullRequest {
	e.importEnv.t.Helper()
	pr, err := e.st.GetPullRequestByNumber(e.importEnv.t.Context(), e.repo.ID, e.pr)
	if err != nil {
		e.importEnv.t.Fatal(err)
	}
	return pr
}

// poll polls and returns the events since the last one.
func (e *contributionEnv) poll() []*domain.UpstreamEvent {
	e.importEnv.t.Helper()
	page, err := e.be.UpstreamEvents(e.importEnv.t.Context(), "orbit", 0, 100)
	if err != nil {
		e.importEnv.t.Fatal(err)
	}
	repo, err := e.st.GetRepoByID(e.importEnv.t.Context(), e.repo.ID)
	if err == nil {
		err = e.poller.PollRepo(domain.WithStoreContext(e.importEnv.t.Context(), e.st), repo, 30)
	}
	if err != nil {
		e.importEnv.t.Fatal(err)
	}
	now, err := e.be.UpstreamEvents(e.importEnv.t.Context(), "orbit", page.LatestSeq, 100)
	if err != nil {
		e.importEnv.t.Fatal(err)
	}
	return now.Events
}

func TestImportContribution(t *testing.T) {
	t.Run("connects the two", func(t *testing.T) {
		e := newContribution(t)
		want := &combinev1.RepoContribution{
			Provider: "github", UpstreamRepoId: "gh-900", ForkRepoId: "gh-901", UpstreamBaseRef: "main", UpstreamName: "acme/app", ForkName: "person-one/app",
			UpstreamVisibility: combinev1.RepoVisibility_REPO_VISIBILITY_PUBLIC, ForkVisibility: combinev1.RepoVisibility_REPO_VISIBILITY_PUBLIC,
			ForkVerified: true, PublishingAccountId: "acct-1", PublishingAccountLogin: "person-one", Revision: 1,
		}
		if got := e.contribution(); got.String() != want.String() {
			t.Errorf("contribution = %v, want %v", got, want)
		}
		if e.repo.UpstreamURL != e.src.URL+"/acme/app.git" || !e.repo.UpstreamByGrant || !e.repo.UpstreamEvents || e.repo.MergeCeiling != domain.MergeCeilingUpstream {
			t.Errorf("repository = %+v", e.repo)
		}
		// Its merge policy, upstream and main branch stay.
		if _, err := e.be.SetMergeCeiling(t.Context(), e.repo.ID, domain.MergeCeilingHuman, e.repo.MergeCeilingRevision); err == nil {
			t.Error("another merge policy was set")
		}
		other, none, on := "https://127.0.0.1/acme/other.git", "", true
		for _, req := range []backend.UpdateUpstreamRequest{{UpstreamURL: &other}, {UpstreamURL: &none}, {AllowTrunkPush: &on}, {AllowTrunkForcePush: &on}} {
			if _, err := e.be.UpdateRepoUpstream(t.Context(), "orbit", req); err == nil {
				t.Errorf("changed: %+v", req)
			}
		}
	})
	for name, c := range map[string]struct {
		change func(*combinev1.StartImportRequest)
		status int
		code   commonv1.ProvisioningErrorCode
	}{
		"another merge policy": {func(r *combinev1.StartImportRequest) { r.MergePolicy = commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY }, 403, codeMergeDenied},
		"no grant":             {func(r *combinev1.StartImportRequest) { r.ForgeGrantId = "" }, 403, codeConsent},
		"no contribution":      {func(r *combinev1.StartImportRequest) { r.Contribution = nil }, 403, codeConsent},
		"another fork":         {func(r *combinev1.StartImportRequest) { r.Contribution.ForkRepoId = "gh-902" }, 403, codeConsent},
		"another upstream":     {func(r *combinev1.StartImportRequest) { r.Contribution.UpstreamRepoId = "gh-901" }, 403, codeConsent},
		"no such branch":       {func(r *combinev1.StartImportRequest) { r.Contribution.UpstreamBaseRef = "gone" }, 400, codeInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			e := newContributionWorld(t)
			req := e.importRequest(e.giveFork())
			c.change(req)
			wantRefusal(t, e.answer(e.post("/provisioning/imports", req)), c.status, c.code)
			e.nothingVisible("")
		})
	}
	t.Run("preview", func(t *testing.T) {
		e := newContributionWorld(t)
		req := previewRequest()
		req.Name, req.ForgeGrantId, req.MergePolicy = "orbit", e.giveFork(), upstreamOnly
		req.Source = &combinev1.PreviewRepoProvisioningRequest_PublicUrl{PublicUrl: e.src.URL + "/acme/app"}
		req.Contribution = e.importRequest("").Contribution
		resp := answered[combinev1.PreviewRepoProvisioningResponse](t, e.answer(e.post("/provisioning/preview", req)), 200)
		if c := resp.GetContribution(); len(resp.GetBlockedReasons()) != 0 || !resp.GetCanPublish() || !c.GetForkVerified() || c.GetForkName() != "person-one/app" {
			t.Errorf("preview = %v", resp)
		}
		req.Contribution.ForkRepoId = "gh-902"
		resp = answered[combinev1.PreviewRepoProvisioningResponse](t, e.answer(e.post("/provisioning/preview", req)), 200)
		if blockedCodes(resp) != "contribution_unverified@contribution" || resp.GetContribution() != nil || resp.GetCanPublish() {
			t.Errorf("preview = %v", resp)
		}
	})
}

func TestContributionVectors(t *testing.T) {
	t.Run("lead-publishes-as-lead", func(t *testing.T) {
		e := newContribution(t)
		e.publish()
		if e.tip(e.forkGit, "wi-1-change") != e.head || e.tip(e.upstreamGit, "wi-1-change") != "" {
			t.Error("the branch is not only in the fork")
		}
		a := e.audits()
		if !slices.ContainsFunc(a, func(a *domain.DelegationAudit) bool {
			return a.Operation == domain.CapDelegateWorkflowPublish && a.ActorSubject == "lead-1" && a.ActorKind == domain.PrincipalAgent
		}) {
			t.Error("the audit doesn't have the Lead")
		}
	})
	t.Run("first-push-never-to-a-fork", func(t *testing.T) {
		e := newContribution(t)
		for _, s := range e.steps("first-push-never-to-a-fork") {
			e.step(s, "service-flow")
		}
		e.unchanged()
	})
	t.Run("upstream-only-no-merge-or-trunk-push", func(t *testing.T) {
		e := newContribution(t)
		e.policy(teamRule, writerRule, delegationRule("service-flow", "team-a"),
			`{"principals": ["*"], "grants": [{"permission": "combine:pr:read", "scope": {"repo": "*"}}, {"permission": "combine:pr:merge", "scope": {"repo": "*"}}, {"permission": "combine:repo:admin", "scope": {"repo": "*"}}]}`)
		e.forge.PutPR(e.upstream, domain.ForgePR{Number: 42, State: domain.ForgePRStateOpen, SourceBranch: "wi-1-change", TargetBranch: "main", HeadRepo: "person-one/app", HeadSHA: e.head})
		s := e.steps("upstream-only-no-merge-or-trunk-push")
		e.step(s[0], "service-flow")
		wantVector(t, s[1], e.answer(e.raw("person-1", "/repos/orbit/upstream/prs/42/merge", string(s[1].Request))))
		e.step(s[2], "service-flow")
		if e.forge.PR(e.upstream, 42).Merged {
			t.Error("it was merged")
		}
		e.unchanged()
	})
	t.Run("upstream-merge-squash-or-rebase", func(t *testing.T) {
		e := newContribution(t)
		if ref := e.open(); ref.GetPrNumber() != 42 || ref.GetUpstreamRepoId() != "gh-900" {
			t.Fatalf("pull request = %v", ref)
		}
		if got := e.poll(); len(got) != 1 || got[0].Action != "opened" || got[0].Number != 42 {
			t.Fatalf("events = %+v", got)
		}
		reads := len(e.forge.Readers("gh-900"))
		if got := e.poll(); len(got) != 0 {
			t.Fatalf("events without a change = %+v", got)
		}
		if n := len(e.forge.Readers("gh-900")) - reads; n > 2 {
			t.Errorf("a poll looked %d times", n)
		}
		// A squash: a commit that nothing here has, on a repository with another owner
		// and name, from a branch with another name.
		squash := e.commitTo(e.upstreamGit, "main", "refs/heads/main^0", "s")
		pr := *e.forge.PR(e.upstream, 42)
		now := time.Now()
		pr.State, pr.Merged, pr.MergeSHA, pr.MergedAt, pr.SourceBranch = domain.ForgePRStateClosed, true, squash, &now, "another-name"
		e.forge.PutPR(e.upstream, pr)
		e.forge.Change(e.upstream, func(r *domain.ForgeRepoInfo) { r.Ref.Owner, r.Ref.Name = "renamed", "orbit" })

		// The person confirms the new owner first.
		if got := e.poll(); len(got) != 0 || e.local().Status != domain.PullRequestStatusOpen {
			t.Fatalf("events of an owner that nobody confirmed = %+v", got)
		}
		e.confirm("renamed/orbit")

		tokens := len(e.gitTokens)
		got := e.poll()
		if len(got) != 1 {
			t.Fatalf("events = %+v", got)
		}
		var want, have map[string]any
		raw, err := json.Marshal(contractMessage(t, "upstream-merge-squash-or-rebase"))
		if err == nil {
			err = json.Unmarshal(raw, &want)
		}
		if raw, merr := json.Marshal(got[0]); err != nil || merr != nil || json.Unmarshal(raw, &have) != nil {
			t.Fatal(err, merr)
		}
		want["merge_sha"] = squash
		if diff := subset("", want, have, map[string]string{"seq": ""}); diff != "" {
			t.Errorf("event: %s", diff)
		}
		if pr := e.local(); pr.Status != domain.PullRequestStatusMerged || pr.HeadSHA != e.head || pr.BaseSHA != e.base {
			t.Errorf("local pull request = %+v", pr)
		}
		if e.tip(e.path("orbit"), "main") != squash {
			t.Error("the upstream branch was not synced")
		}
		if used := e.gitTokens[tokens:]; len(used) == 0 || slices.ContainsFunc(used, func(token string) bool { return token != "" }) {
			t.Errorf("git ran %d times, not always without a credential", len(used))
		}
		if repo, err := e.st.GetRepoByID(t.Context(), e.repo.ID); err != nil || repo.UpstreamURL != e.src.URL+"/renamed/orbit.git" || e.contribution().GetUpstreamName() != "renamed/orbit" {
			t.Errorf("the new name isn't known: %+v, %v", repo, err)
		}
		if got := e.poll(); len(got) != 0 {
			t.Errorf("events after the merge = %+v", got)
		}
	})
}

// contractMessage returns the message of the first step of a vector.
func contractMessage(t *testing.T, id string) json.RawMessage {
	t.Helper()
	return contractVector(t, id)[0].Message
}

func TestContributionPullRequest(t *testing.T) {
	t.Run("the head moved on here", func(t *testing.T) {
		e := newContribution(t)
		e.open()
		e.commitTo(e.path("orbit"), "wi-1-change", e.head, "d")
		pr := *e.forge.PR(e.upstream, 42)
		now := time.Now()
		pr.State, pr.Merged, pr.MergeSHA, pr.MergedAt = domain.ForgePRStateClosed, true, e.base, &now
		e.forge.PutPR(e.upstream, pr)
		e.poll()
		if pr := e.local(); pr.Status != domain.PullRequestStatusOpen {
			t.Errorf("local pull request = %+v", pr)
		}
	})
	t.Run("a pull request of somebody else", func(t *testing.T) {
		e := newContribution(t)
		e.open()
		e.poll()
		pr := *e.forge.PR(e.upstream, 41)
		now := time.Now()
		pr.State, pr.Merged, pr.MergeSHA, pr.MergedAt = domain.ForgePRStateClosed, true, e.base, &now
		e.forge.PutPR(e.upstream, pr)
		if got := e.poll(); len(got) != 0 || e.local().Status != domain.PullRequestStatusOpen {
			t.Errorf("events = %+v", got)
		}
	})
	t.Run("a base that nobody confirmed", func(t *testing.T) {
		e := newContribution(t)
		e.publish()
		req := e.openRequest()
		req.Context.Target.BaseRef = "release"
		wantRefusal(t, e.answer(e.post("/workflow-actions/upstream-pull-requests", req)), 403, codeConsent)
	})
}

func TestContributionChanged(t *testing.T) {
	publish := func(e *contributionEnv) *httptest.ResponseRecorder {
		return e.answer(e.raw("service-flow", "/workflow-actions/publish-branch", string(e.steps("lead-publishes-as-lead")[0].Request)))
	}
	for name, change := range map[string]func(e *contributionEnv){
		"a transferred fork": func(e *contributionEnv) {
			e.forge.Change(e.fork, func(r *domain.ForgeRepoInfo) { r.Ref.Owner = "evil" })
		},
		"a fork that becomes private": func(e *contributionEnv) {
			e.forge.Change(e.fork, func(r *domain.ForgeRepoInfo) { r.Visibility = domain.ForgePrivate })
		},
		"no fork any more": func(e *contributionEnv) { e.forge.Change(e.fork, func(r *domain.ForgeRepoInfo) { r.ForkOf = nil }) },
		"a transferred upstream": func(e *contributionEnv) {
			e.forge.Change(e.upstream, func(r *domain.ForgeRepoInfo) { r.Ref.Owner = "evil" })
		},
		"an upstream that gets hidden": func(e *contributionEnv) {
			e.forge.Change(e.upstream, func(r *domain.ForgeRepoInfo) { r.Visibility = domain.ForgePrivate })
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newContribution(t)
			change(e)
			wantRefusal(t, publish(e), 409, codeConfirm)
			e.unchanged()
			e.wantEnded(e.grant.ID, domain.GrantInvalidated)
			if c := e.contribution(); c.GetForkVerified() || c.GetRevision() != 2 {
				t.Errorf("contribution = %v", c)
			}
		})
	}
	for name, change := range map[string]func(r *domain.ForgeRepoInfo){
		"no reads from another owner":       func(r *domain.ForgeRepoInfo) { r.Ref.Owner = "evil" },
		"no reads from a hidden upstream":   func(r *domain.ForgeRepoInfo) { r.Visibility = domain.ForgePrivate },
		"no reads from another owner, name": func(r *domain.ForgeRepoInfo) { r.Ref.Owner, r.Ref.Name = "evil", "other" },
	} {
		for _, revoked := range []bool{false, true} {
			t.Run(name+map[bool]string{true: " after the grant ended"}[revoked], func(t *testing.T) {
				e := newContribution(t)
				e.remotes["evil/app"], e.remotes["evil/other"] = e.upstreamGit, e.upstreamGit
				e.open()
				e.poll()
				if revoked {
					answered[combinev1.RevokeForgeGrantResponse](t, e.postAs("person-1", "/forge-grants/"+e.grant.ID+"/revoke", &combinev1.RevokeForgeGrantRequest{IdempotencyKey: "k-end"}), 200)
				}
				next := e.commitTo(e.upstreamGit, "main", "refs/heads/main^0", "n")
				pr := *e.forge.PR(e.upstream, 42)
				now := time.Now()
				pr.State, pr.Merged, pr.MergeSHA, pr.MergedAt = domain.ForgePRStateClosed, true, next, &now
				e.forge.PutPR(e.upstream, pr)
				e.forge.Change(e.upstream, change)

				runs := len(e.gitTokens)
				for range 2 {
					var refused *delegation.Error
					if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); !errors.As(err, &refused) || refused.Code != codeConfirm {
						t.Errorf("sync: %v", err)
					}
					if got := e.poll(); len(got) != 0 {
						t.Errorf("events = %+v", got)
					}
				}
				if len(e.gitTokens) != runs || e.tip(e.path("orbit"), "main") != e.base || e.local().Status != domain.PullRequestStatusOpen {
					t.Error("something was read")
				}
				repo, err := e.st.GetRepoByID(t.Context(), e.repo.ID)
				if err != nil || repo.UpstreamURL != e.repo.UpstreamURL {
					t.Errorf("repository = %+v, %v", repo, err)
				}
				if c := e.contribution(); c.GetUpstreamName() != "acme/app" || c.GetForkVerified() || c.GetRevision() != 2 {
					t.Errorf("contribution = %v", c)
				}
			})
		}
	}
	t.Run("another owner that the person confirms", func(t *testing.T) {
		e := newContribution(t)
		e.remotes["evil/app"] = e.upstreamGit
		e.forge.Change(e.upstream, func(r *domain.ForgeRepoInfo) { r.Ref.Owner = "evil" })
		next := e.commitTo(e.upstreamGit, "main", "refs/heads/main^0", "n")
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); err == nil {
			t.Fatal("it was synced")
		}
		e.confirm("evil/app")
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); err != nil || e.tip(e.path("orbit"), "main") != next {
			t.Errorf("sync: %v", err)
		}
		e.poll()
		if c := e.contribution(); c.GetUpstreamName() != "evil/app" || !c.GetForkVerified() {
			t.Errorf("contribution = %v", c)
		}
		if repo, err := e.st.GetRepoByID(t.Context(), e.repo.ID); err != nil || repo.UpstreamURL != e.src.URL+"/evil/app.git" {
			t.Errorf("repository = %+v, %v", repo, err)
		}
	})
	t.Run("a poll finds the new name", func(t *testing.T) {
		e := newContribution(t)
		e.open()
		e.forge.Change(e.upstream, func(r *domain.ForgeRepoInfo) { r.Ref.Name = "renamed" })
		e.poll()
		if c := e.contribution(); c.GetUpstreamName() != "acme/renamed" || !c.GetForkVerified() {
			t.Errorf("contribution = %v", c)
		}
		if repo, err := e.st.GetRepoByID(t.Context(), e.repo.ID); err != nil || repo.UpstreamURL != e.src.URL+"/acme/renamed.git" {
			t.Errorf("repository = %+v, %v", repo, err)
		}
	})
	t.Run("a renamed upstream", func(t *testing.T) {
		e := newContribution(t)
		e.forge.Change(e.upstream, func(r *domain.ForgeRepoInfo) { r.Ref.Name = "renamed" })
		e.upstream.Name = "renamed"
		if ref := e.open(); ref.GetPrNumber() != 42 {
			t.Errorf("pull request = %v", ref)
		}
		next := e.commitTo(e.upstreamGit, "main", "refs/heads/main^0", "n")
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); err != nil || e.tip(e.path("orbit"), "main") != next {
			t.Errorf("sync: %v", err)
		}
		e.people.Check(t.Context())
		if c := e.contribution(); c.GetUpstreamName() != "acme/renamed" || !c.GetForkVerified() {
			t.Errorf("contribution = %v", c)
		}
	})
	t.Run("syncs without a grant and is given access again", func(t *testing.T) {
		e := newContribution(t)
		answered[combinev1.RevokeForgeGrantResponse](t, e.postAs("person-1", "/forge-grants/"+e.grant.ID+"/revoke", &combinev1.RevokeForgeGrantRequest{IdempotencyKey: "k-end"}), 200)
		next := e.commitTo(e.upstreamGit, "main", "refs/heads/main^0", "n")
		if _, err := e.be.SyncUpstream(t.Context(), "orbit", backend.SyncOptions{}); err != nil || e.tip(e.path("orbit"), "main") != next {
			t.Errorf("sync: %v", err)
		}
		wantRefusal(t, publish(e), 403, codeConsent)
		e.confirm("acme/app")
		e.publish()
		// Access to only one of them is not for this repository.
		plain := newRepoGrant()
		plain.Target = &combinev1.CreateForgeGrantRequest_RepositoryUrl{RepositoryUrl: e.src.URL + "/person-one/app"}
		plain.AllowedActions, plain.IdempotencyKey, plain.ProjectId, plain.RepoId = []combinev1.ForgeGrantAction{actPush}, "k-plain", "prj-1", repoID(e.repo)
		wantRefusal(t, e.answer(e.postAs("person-1", "/forge-grants", plain)), 400, codeInvalid)
	})
}
