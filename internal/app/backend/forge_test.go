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
	"github.com/Work-Fort/Combine/tests/testports"
	"github.com/Work-Fort/Combine/tests/teststore"
)

func TestForgeDriftSweep(t *testing.T) {
	ctx := t.Context()
	st := teststore.Open(t)

	f := fake.New()
	f.Put(domain.ForgeRepoRef{Host: domain.ForgeHostGitHub, Owner: "acme", Name: "app"}, forgetest.FixtureSettings(), forgetest.FixtureRules())
	dp := t.TempDir()
	be := New(ctx, st, BackendConfig{Ports: testports.New(dp), Forge: f, UpstreamAllowPrivate: true}, log.Default())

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

// TestSetForgeDesiredAdminBypassAndLockoutOverride: callers who are not super
// admins may change the bypass actors of trunk rules and override the lockout
// guard; both are audited, on every store.
func TestSetForgeDesiredAdminBypassAndLockoutOverride(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		ctx := t.Context()
		f := fake.New()
		f.Put(domain.ForgeRepoRef{Host: domain.ForgeHostGitHub, Owner: "acme", Name: "app"}, forgetest.FixtureSettings(), forgetest.FixtureRules())
		dp := t.TempDir()
		be := New(ctx, st, BackendConfig{Ports: testports.New(dp), Forge: f, UpstreamAllowPrivate: true}, log.Default())
		repo := "guard/app-" + uuid.NewString()[:8]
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
		change := ForgeDesiredChange{Settings: trunk(team), CreatedBy: "adm", ActorID: "sub-adm", Action: "test"}
		if d, err := be.SetForgeDesired(ctx, repo, change); err != nil || d.Revision != 1 {
			t.Fatalf("bypass change: %+v, %v", d, err)
		}
		// Neither an unchanged bypass list nor an allow_lockout that overrides
		// nothing is audited.
		change.AllowLockout = true
		if d, err := be.SetForgeDesired(ctx, repo, change); err != nil || d.Revision != 2 {
			t.Fatalf("keeping the bypass list: %+v, %v", d, err)
		}

		// A lockout is refused unless the caller overrides the guard.
		change.Settings = domain.ForgeDesiredSettings{BranchRules: []domain.ForgeBranchRule{{Name: "pr", Targets: []string{"main"}, RequirePullRequest: &yes}}}
		change.AllowLockout = false
		_, err := be.SetForgeDesired(ctx, repo, change)
		if !errors.Is(err, domain.ErrForgeLockout) || !strings.Contains(err.Error(), "override the guard with allow_lockout") || strings.Contains(err.Error(), "super admin") {
			t.Fatalf("lockout: %v", err)
		}
		change.AllowLockout = true
		if d, err := be.SetForgeDesired(ctx, repo, change); err != nil || d.Revision != 3 {
			t.Fatalf("lockout override: %+v, %v", d, err)
		}

		records, err := st.ListSuperAdminAudit(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		var bypass, override, total int
		for _, a := range records {
			if !strings.Contains(a.Detail, repo) {
				continue
			}
			total++
			if a.ActorID != "sub-adm" || a.Result != domain.SuperAdminAuditApplied {
				t.Errorf("audit record = %+v", a)
			}
			if strings.Contains(a.Detail, `bypass_actors of trunk branch rule "trunk"`) && strings.Contains(a.Detail, "desired revision 1") {
				bypass++
			}
			if strings.Contains(a.Detail, "overriding the lockout guard (allow_lockout)") && strings.Contains(a.Detail, "desired revision 3") {
				override++
			}
		}
		if total != 2 || bypass != 1 || override != 1 {
			t.Errorf("audit: %d records, %d bypass, %d override: %+v", total, bypass, override, records)
		}
	})
}
