package jobs

import (
	"io"
	"path/filepath"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	infra "github.com/Work-Fort/Combine/internal/infra"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/tests/testports"
)

// The sweep syncs every repository whose sync mode is auto, and only those. A
// failed sync is recorded on the repository.
func TestUpstreamSyncSweepsAutoRepos(t *testing.T) {
	st, err := infra.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := log.New(io.Discard)
	ctx := log.WithContext(config.WithContext(t.Context(), config.DefaultConfig()), logger)
	dir := t.TempDir()
	be := backend.New(ctx, st, backend.BackendConfig{
		Ports:                testports.New(dir),
		UpstreamAllowedHosts: []string{"127.0.0.1"}, UpstreamAllowPrivate: true,
	}, logger)
	ctx = backend.WithContext(ctx, be)

	// Nothing listens on the upstream, so every sync that runs fails.
	modes := map[string]string{
		"auto": domain.UpstreamSyncAuto, "manual": domain.UpstreamSyncManual, "off": domain.UpstreamSyncOff,
	}
	for name, mode := range modes {
		if err := st.CreateRepo(ctx, &domain.Repo{
			Name: name, UpstreamURL: "https://127.0.0.1:1/" + name + ".git", UpstreamSyncMode: mode,
			UpstreamPublicBranches: []string{"main"}, UpstreamPublicTags: []string{"v*"},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := git.InitWithRefFormat(ctx, filepath.Join(dir, "repos", name+".git"), true, domain.RefFormatFiles); err != nil {
			t.Fatal(err)
		}
	}

	(&upstreamSync{}).Func(ctx)()

	for name := range modes {
		r, err := st.GetRepoByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		synced := r.UpstreamLastSyncAt != nil
		if synced != (name == "auto") {
			t.Errorf("%s: synced = %v", name, synced)
		}
		if name == "auto" && (r.UpstreamLastSyncStatus != "error" || r.UpstreamLastSyncError == "") {
			t.Errorf("auto: last sync = %q, %q", r.UpstreamLastSyncStatus, r.UpstreamLastSyncError)
		}
	}
}
