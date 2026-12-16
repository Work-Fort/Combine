package backend

import (
	"errors"
	"path/filepath"
	"testing"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

func TestForgeDriftSweep(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close() //nolint:errcheck

	f := fake.New()
	f.Put(domain.ForgeRepoRef{Host: githubHost, Owner: "acme", Name: "app"}, forgetest.FixtureSettings(), forgetest.FixtureRules())
	dp := t.TempDir()
	be := New(ctx, st, BackendConfig{RepoDir: filepath.Join(dp, "repos"), DataDir: dp, Forge: f, UpstreamAllowPrivate: true}, log.Default())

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
	if _, err := be.SetForgeDesired(ctx, "drift/app", domain.ForgeDesiredSettings{Settings: &domain.ForgeRepoSettings{Description: &desc}}, "kaz", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := be.SetForgeDesired(ctx, "drift/gone", domain.ForgeDesiredSettings{BranchRules: []domain.ForgeBranchRule{}}, "kaz", ""); err != nil {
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
