package backend

import (
	"errors"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestForgeDriftSweep(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close() //nolint:errcheck

	f := fake.New()
	f.Put(domain.ForgeRepoRef{Host: domain.ForgeHostGitHub, Owner: "acme", Name: "app"}, forgetest.FixtureSettings(), forgetest.FixtureRules())
	dp := t.TempDir()
	be := New(ctx, st, BackendConfig{Ports: testports.New(dp), DataDir: dp, Forge: f, UpstreamAllowPrivate: true}, log.Default())

	for _, r := range []*domain.Repo{
		{Name: "drift/app", UpstreamURL: "https://github.com/acme/app.git"},
		{Name: "drift/gone", UpstreamURL: "https://github.com/acme/gone"},
		{Name: "drift/unmanaged", UpstreamURL: "https://github.com/acme/app"},
	} {
		if err := st.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	desc := "Something else"
	if _, err := be.SetForgeDesired(ctx, "drift/app", ForgeDesiredChange{Settings: domain.ForgeDesiredSettings{Settings: &domain.ForgeRepoSettings{Description: &desc}}, CreatedBy: "kaz"}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.SetForgeDesired(ctx, "drift/gone", ForgeDesiredChange{Settings: domain.ForgeDesiredSettings{BranchRules: []domain.ForgeBranchRule{}}, CreatedBy: "kaz"}); err != nil {
		t.Fatal(err)
	}

	calls := f.Calls()
	be.ForgeDriftSweep(ctx)
	if got := testutil.ToFloat64(forgeDriftGauge.WithLabelValues("drift/app")); got != 1 {
		t.Errorf("combine_forge_drift{repo=drift/app} = %v, want 1", got)
	}
	if n := testutil.CollectAndCount(forgeDriftGauge); n != 1 {
		t.Errorf("drift series = %d, want only drift/app (unmanaged has no desired state, gone failed)", n)
	}
	if f.Calls() == calls {
		t.Error("the sweep did not read the forge")
	}

	res, err := be.ForgeDiff(ctx, "drift/app")
	if err != nil {
		t.Fatal(err)
	}
	if res.LastReport == nil || res.LastReport.Drifted != 1 || res.LastReport.Revision != 1 {
		t.Errorf("last report = %+v", res.LastReport)
	}
	if res, err := be.ForgeDiff(ctx, "drift/gone"); !errors.Is(err, domain.ErrForgeRepoNotFound) {
		t.Errorf("diff of a missing forge repo = %+v, %v", res, err)
	}
	if _, err := be.ForgeDiff(ctx, "drift/unmanaged"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("diff without desired settings = %v, want ErrNotFound", err)
	}
}

// Changing a trunk rule's bypass list and overriding the lockout guard are
// for super admins; both are audited, refused or applied, on every store.
func TestSetForgeDesiredSuperAdminOnly(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		f := fake.New()
		f.Put(domain.ForgeRepoRef{Host: domain.ForgeHostGitHub, Owner: "acme", Name: "app"}, forgetest.FixtureSettings(), forgetest.FixtureRules())
		dp := t.TempDir()
		be := New(ctx, st, BackendConfig{Ports: testports.New(dp), DataDir: dp, Forge: f, UpstreamAllowPrivate: true}, log.Default())
		repo := "sa/app-" + uuid.NewString()[:8]
		if err := st.CreateRepo(ctx, &domain.Repo{Name: repo, UpstreamURL: "https://github.com/acme/app", UpstreamAllowTrunkPush: true}); err != nil {
			t.Fatal(err)
		}
		yes := true
		trunk := func(bypass ...domain.ForgeBypassActor) domain.ForgeDesiredSettings {
			r := domain.ForgeBranchRule{Name: "trunk", Targets: []string{domain.ForgeTargetDefaultBranch}, BlockDeletion: &yes}
			if bypass != nil {
				r.BypassActors = &bypass
			}
			return domain.ForgeDesiredSettings{BranchRules: []domain.ForgeBranchRule{r}}
		}
		team := domain.ForgeBypassActor{Type: "team", ID: "9"}
		admin := ForgeDesiredChange{Settings: trunk(team), CreatedBy: "adm", ActorID: "sub-adm", Action: "test"}
		if _, err := be.SetForgeDesired(ctx, repo, admin); !errors.Is(err, domain.ErrSuperAdminRequired) {
			t.Fatalf("admin bypass change: %v", err)
		}
		boss := admin
		boss.CreatedBy, boss.ActorID, boss.SuperAdmin = "boss", "sub-boss", true
		if d, err := be.SetForgeDesired(ctx, repo, boss); err != nil || d.Revision != 1 {
			t.Fatalf("super admin bypass change: %+v, %v", d, err)
		}
		// Unchanged bypass lists are not reserved.
		if d, err := be.SetForgeDesired(ctx, repo, admin); err != nil || d.Revision != 2 {
			t.Fatalf("admin keeping the bypass list: %+v, %v", d, err)
		}

		// A lockout, refused unless a super admin overrides it.
		locked := domain.ForgeDesiredSettings{BranchRules: []domain.ForgeBranchRule{{Name: "pr", Targets: []string{"main"}, RequirePullRequest: &yes}}}
		admin.Settings, boss.Settings = locked, locked
		if _, err := be.SetForgeDesired(ctx, repo, admin); !errors.Is(err, domain.ErrForgeLockout) {
			t.Fatalf("admin lockout: %v", err)
		}
		admin.AllowLockout, boss.AllowLockout = true, true
		if _, err := be.SetForgeDesired(ctx, repo, admin); !errors.Is(err, domain.ErrSuperAdminRequired) {
			t.Fatalf("admin override: %v", err)
		}
		if d, err := be.SetForgeDesired(ctx, repo, boss); err != nil || d.Revision != 3 {
			t.Fatalf("super admin override: %+v, %v", d, err)
		}

		records, err := st.ListSuperAdminAudit(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, a := range records {
			if strings.Contains(a.Detail, repo) {
				got[a.ActorID+" "+a.Result]++
			}
		}
		if got["sub-adm refused"] != 2 || got["sub-boss applied"] != 2 || len(got) != 2 {
			t.Errorf("audit = %v", got)
		}
	})
}
