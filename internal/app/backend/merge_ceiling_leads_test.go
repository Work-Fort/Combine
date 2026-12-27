package backend

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/tests/testports"
)

// fakeLeads is what Hive says about Leads now.
type fakeLeads struct {
	projects map[string][]string
	err      error
	asked    int
}

func (f *fakeLeads) CurrentProjectLeads(context.Context) (domain.ProjectLeads, error) {
	f.asked++
	var team domain.Team
	for id, agents := range f.projects {
		team.Projects = append(team.Projects, domain.TeamProject{ID: id, LeadAgentIDs: agents})
		for _, a := range agents {
			team.Members = append(team.Members, domain.TeamMember{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: a}})
		}
	}
	return domain.NewProjectLeads([]domain.Team{team}), f.err
}

// asProven is a caller whose certificate proves the agent.
func asProven(ctx context.Context, agent string) context.Context {
	return domain.WithCaller(ctx, domain.Caller{
		Subject: agent, Username: agent, AuthMethod: "mtls", Type: domain.IdentityTypeAgent,
		Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: agent},
	})
}

func setProject(t *testing.T, d *Backend, name, project string) {
	t.Helper()
	repo, err := d.store.GetRepoByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.SetRepoProject(t.Context(), repo.ID, project); err != nil {
		t.Fatal(err)
	}
	d.cache.Delete(name)
}

func TestCeilingCaller(t *testing.T) {
	be := &Backend{cfg: BackendConfig{Ports: testports.New(t.TempDir())}}
	ctx := t.Context()
	key := domain.WithCaller(ctx, domain.Caller{
		Subject: "sub-1", AuthMethod: "ssh", Type: domain.IdentityTypeUser, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-1"},
	})
	for name, c := range map[string]struct {
		ctx  context.Context
		want domain.CeilingCaller
	}{
		"nobody":                {ctx, domain.CeilingCaller{}},
		"person":                {asPerson(ctx), domain.CeilingCaller{Person: true}},
		"agent":                 {asProven(ctx, "lead"), domain.CeilingCaller{AgentID: "lead"}},
		"agent without a proof": {asAgent(ctx), domain.CeilingCaller{}},
		"key of a person":       {key, domain.CeilingCaller{}},
	} {
		if got := be.CeilingCaller(c.ctx); got != c.want {
			t.Errorf("%s = %+v", name, got)
		}
	}
}

func TestPublishBranch_LeadCeiling(t *testing.T) {
	f := newForceFixture(t)
	f.settings(true, true)
	hive := &fakeLeads{projects: map[string][]string{"prj_1": {"lead"}, "prj_2": {"sibling"}}}
	f.be.cfg.ProjectLeads = hive
	setProject(t, f.be, forceRepo, "prj_1")
	setCeiling(t, f.be, forceRepo, domain.MergeCeilingLead)
	publish := func(ctx context.Context, as string) error {
		_, err := f.be.PublishBranch(ctx, forceRepo, PublishBranchOptions{
			Branch: "feat", UpstreamBranch: as, ForceWithLease: &f.old, CallerIsAdmin: true, Caller: &domain.Identity{ID: "x", Username: "x"},
		})
		return err
	}
	lead := asProven(t.Context(), "lead")
	refused := func(when string, ctx context.Context) {
		t.Helper()
		err := publish(ctx, "main")
		if !errors.Is(err, domain.ErrMergeCeiling) || domain.QueuedLeadFailure(err) != domain.QueuedFailureConsentMissing {
			t.Errorf("%s: %v, want ErrMergeCeiling for a missing Lead", when, err)
		}
		f.wantUpstream("main", f.old)
	}
	refused("sibling Lead", asProven(t.Context(), "sibling"))
	refused("other agent", asProven(t.Context(), "bot"))
	refused("agent named like the Lead, without proof", asAgent(t.Context()))
	refused("nobody", t.Context())

	// Each call asks Hive again, so a write that waited sees the change.
	hive.projects["prj_1"] = nil
	refused("removed Lead", lead)
	hive.projects["prj_1"] = []string{"lead"}
	setProject(t, f.be, forceRepo, "")
	refused("unlinked repository", lead)
	setProject(t, f.be, forceRepo, "prj_1")

	hive.err = errors.New("down")
	if err := publish(lead, "main"); errors.Is(err, domain.ErrMergeCeiling) || domain.QueuedLeadFailure(err) != domain.QueuedFailureUnavailable {
		t.Errorf("Hive down: %v", err)
	}
	f.wantUpstream("main", f.old)
	asked := hive.asked
	if err := publish(asProven(t.Context(), "bot"), "feat"); err != nil {
		t.Errorf("agent publishes a feature branch: %v", err)
	}
	if hive.asked != asked {
		t.Error("asked Hive about a feature branch")
	}
	hive.err = nil
	if err := publish(lead, "main"); err != nil {
		t.Errorf("Lead publishes main: %v", err)
	}
	f.wantUpstream("main", f.rewrite)
}

// A Lead may merge, but not choose what the main branch follows.
func TestUpstreamURL_LeadCeiling(t *testing.T) {
	f := newForceFixture(t)
	f.be.cfg.ProjectLeads = &fakeLeads{projects: map[string][]string{"prj_1": {"lead"}}}
	setProject(t, f.be, forceRepo, "prj_1")
	setCeiling(t, f.be, forceRepo, domain.MergeCeilingLead)
	lead, person := asProven(t.Context(), "lead"), asPerson(t.Context())
	repo, err := f.store.GetRepoByName(t.Context(), forceRepo)
	if err != nil {
		t.Fatal(err)
	}
	original, other, none := repo.UpstreamURL, "https://127.0.0.1/other.git", ""
	change := func(ctx context.Context, url string) error {
		_, err := f.be.UpdateRepoUpstream(ctx, forceRepo, UpdateUpstreamRequest{UpstreamURL: &url})
		return err
	}
	for name, url := range map[string]string{"replace": other, "clear": none} {
		if err := change(lead, url); !errors.Is(err, domain.ErrMergeCeiling) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := change(lead, original); err != nil {
		t.Errorf("same URL: %v", err)
	}
	r, err := f.be.OpenRepo(forceRepo)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"main", "trunk-2"} {
		runTestGit(t, repoDir(r), "update-ref", "refs/heads/"+b, f.old+"~1")
	}
	if _, err := f.be.SyncUpstream(lead, forceRepo, SyncOptions{}); err != nil {
		t.Errorf("sync: %v", err)
	}
	if err := change(person, none); err != nil {
		t.Fatalf("person clears it: %v", err)
	}
	if err := change(lead, other); !errors.Is(err, domain.ErrMergeCeiling) {
		t.Errorf("set: %v", err)
	}
	if err := change(person, original); err != nil {
		t.Errorf("person sets it: %v", err)
	}
}

func TestForgePRMerge_LeadCeiling(t *testing.T) {
	e, x, _ := newLocalPREnv(t, nil)
	hive := &fakeLeads{projects: map[string][]string{"prj_1": {"lead"}, "prj_2": {"sibling"}}}
	e.be.cfg.ProjectLeads = hive
	setProject(t, e.be, "org/app", "prj_1")
	setCeiling(t, e.be, "org/app", domain.MergeCeilingLead)
	merge := func(agent string, caps ...string) error {
		_, err := e.be.MergeForgePullRequest(asProven(t.Context(), agent), "org/app", forgetest.PROpen,
			ForgePRMergeInput{HeadSHA: x.ref("refs/heads/feature/a")}, bot, e.allow(caps...))
		return err
	}
	if err := merge("sibling", "pr:merge"); !errors.Is(err, domain.ErrMergeCeiling) {
		t.Errorf("sibling Lead: %v", err)
	}
	if err := merge("lead"); !errors.Is(err, ErrForgePRForbidden) {
		t.Errorf("Lead without pr:merge: %v", err)
	}
	hive.err = errors.New("down")
	if err := merge("lead", "pr:merge"); !errors.Is(err, domain.ErrProjectLeadsUnavailable) {
		t.Errorf("Hive down: %v", err)
	}
	if got := len(e.f.PRMerges(prRef, forgetest.PROpen)); got != 0 {
		t.Errorf("%d merges reached the forge", got)
	}
	hive.err = nil
	if err := merge("lead", "pr:merge"); !errors.Is(err, domain.ErrReviewNeeded) {
		t.Errorf("without a review: %v", err)
	}
	head := x.ref("refs/heads/feature/a")
	approve := func(sha string) {
		e.f.PutPRReview(prRef, forgetest.PROpen, domain.ForgePRReview{Author: "reviewer", State: domain.ForgePRReviewApproved, HeadSHA: sha, Trusted: true})
	}
	approve(strings.Repeat("9", 40))
	if err := merge("lead", "pr:merge"); !errors.Is(err, domain.ErrReviewNeeded) {
		t.Errorf("with a review of another commit: %v", err)
	}
	approve(head)
	if err := merge("lead", "pr:merge"); !errors.Is(err, domain.ErrChecksNeeded) {
		t.Errorf("without the required check: %v", err)
	}
	e.f.PutChecks(prRef, head, []domain.ForgeCheck{{Name: "ci/test", State: domain.ForgeCheckSuccess}})
	if err := merge("lead", "pr:merge"); err != nil {
		t.Errorf("Lead: %v", err)
	}
}

// Whoever chooses the project chooses the Leads.
func TestSetProject_Ceiling(t *testing.T) {
	f := newForceFixture(t)
	setProject(t, f.be, forceRepo, "prj_1")
	stale, err := f.store.GetRepoByName(t.Context(), forceRepo)
	if err != nil {
		t.Fatal(err)
	}
	link := func(ctx context.Context, project string, refused bool) {
		t.Helper()
		before, err := f.store.GetRepoByName(t.Context(), forceRepo)
		if err != nil {
			t.Fatal(err)
		}
		// The copy of the caller doesn't have the ceiling.
		err = f.be.SetProject(ctx, stale, project)
		want := project
		if refused {
			want = before.ProjectID
		}
		var ceiling *domain.MergeCeilingError
		if errors.As(err, &ceiling) != refused || !refused && err != nil {
			t.Errorf("ceiling %d, link to %q: %v", before.MergeCeiling, project, err)
		}
		if after, err := f.store.GetRepoByName(t.Context(), forceRepo); err != nil || after.ProjectID != want {
			t.Errorf("ceiling %d, project = %+v, %v, want %q", before.MergeCeiling, after, err, want)
		}
	}
	lead, person := asProven(t.Context(), "lead"), asPerson(t.Context())
	link(lead, "prj_2", false)
	for _, c := range []domain.MergeCeiling{domain.MergeCeilingLead, domain.MergeCeilingHuman, domain.MergeCeilingUpstream} {
		setCeiling(t, f.be, forceRepo, c)
		link(person, "prj_1", false)
		link(lead, "prj_2", true)
		link(lead, "", true)
		link(t.Context(), "prj_2", true)
		link(lead, "prj_1", false) // no change
		link(person, "", false)
		link(lead, "prj_2", true)
	}
}
