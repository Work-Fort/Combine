package backend

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestParseUpstreamRepo(t *testing.T) {
	owner, name, err := ParseUpstreamRepo("Work-Fort/Combine")
	if err != nil || owner != "Work-Fort" || name != "Combine" {
		t.Errorf("ParseUpstreamRepo(Work-Fort/Combine) = %q, %q, %v", owner, name, err)
	}
	if _, _, err := ParseUpstreamRepo("acme/my_repo.v2"); err != nil {
		t.Errorf("ParseUpstreamRepo(acme/my_repo.v2) = %v", err)
	}
	for _, in := range []string{
		"", "acme", "acme/", "/repo", "acme/repo/extra",
		"https://github.com/acme/repo", "http://github.com/acme/repo", "git@github.com:acme/repo.git",
		"github.com/acme/repo", "acme/repo.git", "acme/repo.GIT", "acme /repo", "acme/re po", " acme/repo",
		"acme/..", "acme/.", "../repo", "acme/../x", "-acme/repo", "acme-/repo", "ac_me/repo", "acme/re:po",
		"acme/" + strings.Repeat("x", 101),
	} {
		if _, _, err := ParseUpstreamRepo(in); !errors.Is(err, ErrUpstreamValidation) {
			t.Errorf("ParseUpstreamRepo(%q) = %v, want ErrUpstreamValidation", in, err)
		}
	}
}

type createUpstreamEnv struct {
	be        *Backend
	st        domain.Store
	forge     *fake.Forge
	tokenFile string
	bare      string
}

// newCreateUpstreamEnv serves an empty bare repository as
// <web>/<owner>/upstream.git, standing in for a repository GitHub has just
// created without an initial commit.
func newCreateUpstreamEnv(t *testing.T, forgeOpts ...fake.Option) *createUpstreamEnv {
	t.Helper()
	ctx := t.Context()
	bare := filepath.Join(t.TempDir(), "upstream.git")
	if _, err := git.InitWithRefFormat(ctx, bare, true, domain.RefFormatFiles); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "gh-token")
	if err := os.WriteFile(tokenFile, []byte("ghp_create_secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	upstreamURL, caFile, _ := startTLSGitUpstream(t, bare, func() string { return "" })

	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := fake.New(forgeOpts...)
	dp := t.TempDir()
	be := New(ctx, st, BackendConfig{
		Ports:                testports.New(dp),
		DataDir:              dp,
		Settings:             tokenFileSettings(t, st, filepath.Dir(tokenFile), tokenFile),
		UpstreamAllowedHosts: []string{"127.0.0.1"},
		UpstreamAllowPrivate: true,
		UpstreamCACert:       caFile,
		Forge:                f,
	}, log.Default())
	be.githubWebURL = strings.TrimSuffix(upstreamURL, "/upstream.git")
	return &createUpstreamEnv{be: be, st: st, forge: f, tokenFile: tokenFile, bare: bare}
}

func TestCreateUpstreamRepository(t *testing.T) {
	ctx := t.Context()
	env := newCreateUpstreamEnv(t)

	repo, syncRes, err := env.be.CreateUpstreamRepository(ctx, "infra/upstream", nil, CreateUpstreamRepoRequest{
		Upstream:       "acme/upstream",
		Description:    "Created from Combine",
		Private:        true,
		PublicBranches: []string{"master"},
		PublicTags:     []string{"v*"},
		AllowTrunkPush: true,
	})
	if err != nil {
		t.Fatalf("CreateUpstreamRepository: %v", err)
	}

	created := env.forge.Created()
	want := domain.ForgeCreateRepoRequest{
		Ref:         domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "upstream"},
		Description: "Created from Combine", Private: true, AutoInit: false,
	}
	if len(created) != 1 || created[0] != want {
		t.Fatalf("forge created %+v, want %+v", created, want)
	}
	if len(syncRes.Branches) != 0 || len(syncRes.Tags) != 0 {
		t.Errorf("initial sync of an empty upstream = %+v", syncRes)
	}
	if repo.UpstreamLastSyncStatus != "ok" || repo.UpstreamSyncMode != domain.UpstreamSyncManual || !repo.Private ||
		!repo.UpstreamAllowTrunkPush || repo.Description != "Created from Combine" {
		t.Errorf("repo = %+v", repo)
	}
	if !strings.HasSuffix(repo.UpstreamURL, "/acme/upstream.git") {
		t.Errorf("upstream URL = %q", repo.UpstreamURL)
	}
	r, err := env.be.OpenRepo("infra/upstream")
	if err != nil {
		t.Fatal(err)
	}
	if head := runTestGit(t, repoDir(r), "symbolic-ref", "HEAD"); head != "refs/heads/master" {
		t.Errorf("HEAD = %q, want refs/heads/master", head)
	}

	// The name is now taken locally: refused before the forge is called.
	calls := env.forge.Calls()
	if _, _, err := env.be.CreateUpstreamRepository(ctx, "infra/upstream", nil, CreateUpstreamRepoRequest{Upstream: "acme/other"}); !errors.Is(err, domain.ErrRepoExist) {
		t.Errorf("second create = %v, want ErrRepoExist", err)
	}
	if env.forge.Calls() != calls {
		t.Error("the forge was called for a repository that exists locally")
	}
}

func TestCreateUpstreamRepositoryGlobBranchKeepsHead(t *testing.T) {
	env := newCreateUpstreamEnv(t)
	if _, _, err := env.be.CreateUpstreamRepository(t.Context(), "globbed", nil, CreateUpstreamRepoRequest{
		Upstream: "acme/upstream", PublicBranches: []string{"release/*"},
	}); err != nil {
		t.Fatal(err)
	}
	r, err := env.be.OpenRepo("globbed")
	if err != nil {
		t.Fatal(err)
	}
	if head := runTestGit(t, repoDir(r), "symbolic-ref", "HEAD"); head == "refs/heads/release/*" {
		t.Errorf("HEAD = %q, a glob", head)
	}
}

func TestCreateUpstreamRepositoryPreflight(t *testing.T) {
	ctx := t.Context()
	env := newCreateUpstreamEnv(t)
	if err := env.st.CreateRepo(ctx, &domain.Repo{Name: "taken"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoPath(env.be, "ondisk"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		req  CreateUpstreamRepoRequest
		want error
	}{
		{"taken", CreateUpstreamRepoRequest{Upstream: "acme/upstream"}, domain.ErrRepoExist},
		{"ondisk", CreateUpstreamRepoRequest{Upstream: "acme/upstream"}, domain.ErrRepoExist},
		{"url", CreateUpstreamRepoRequest{Upstream: "https://github.com/acme/upstream"}, ErrUpstreamValidation},
		{"bad-mode", CreateUpstreamRepoRequest{Upstream: "acme/upstream", SyncMode: "sometimes"}, ErrUpstreamValidation},
		{"bad-branch", CreateUpstreamRepoRequest{Upstream: "acme/upstream", PublicBranches: []string{"*"}}, ErrUpstreamValidation},
		{"bad-workflow", CreateUpstreamRepoRequest{Upstream: "acme/upstream", ReleaseWorkflow: "a\nb"}, ErrUpstreamValidation},
		{"bad name", CreateUpstreamRepoRequest{Upstream: "acme/upstream"}, ErrUpstreamValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := env.be.CreateUpstreamRepository(ctx, tc.name, nil, tc.req); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}

	if err := os.Remove(env.tokenFile); err != nil {
		t.Fatal(err)
	}
	if _, _, err := env.be.CreateUpstreamRepository(ctx, "notoken", nil, CreateUpstreamRepoRequest{Upstream: "acme/upstream"}); !errors.Is(err, domain.ErrForgeTokenUnavailable) {
		t.Errorf("without a token = %v, want ErrForgeTokenUnavailable", err)
	}
	if n := env.forge.Calls(); n != 0 {
		t.Errorf("forge calls = %d, want none before every check passed", n)
	}
}

func TestCreateUpstreamRepositoryForgeExists(t *testing.T) {
	env := newCreateUpstreamEnv(t)
	env.forge.Put(domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "upstream"}, domain.ForgeRepoSettings{}, nil)
	_, _, err := env.be.CreateUpstreamRepository(t.Context(), "exists", nil, CreateUpstreamRepoRequest{Upstream: "acme/upstream"})
	if !errors.Is(err, domain.ErrForgeRepoExists) || !strings.Contains(err.Error(), "combine repos import exists --upstream https://github.com/acme/upstream.git") {
		t.Fatalf("err = %v, want ErrForgeRepoExists with import advice", err)
	}
	if _, err := os.Stat(repoPath(env.be, "exists")); !os.IsNotExist(err) {
		t.Errorf("local repo dir: %v", err)
	}
}

func TestCreateUpstreamRepositoryForgeDenied(t *testing.T) {
	env := newCreateUpstreamEnv(t, fake.WithCreateError(&domain.ForgePermissionError{Permission: "administration:write"}))
	_, _, err := env.be.CreateUpstreamRepository(t.Context(), "denied", nil, CreateUpstreamRepoRequest{Upstream: "acme/upstream"})
	if !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Fatalf("err = %v, want ErrForgeAccessDenied", err)
	}
	var partial *PartialUpstreamCreateError
	if errors.As(err, &partial) {
		t.Error("a refused creation is reported as a partial one")
	}
}

// When the forge created the repository but the local setup fails, the local
// repository is removed and the error says how to import the forge's one.
func TestCreateUpstreamRepositoryPartialFailure(t *testing.T) {
	ctx := t.Context()
	env := newCreateUpstreamEnv(t)
	// The test server only serves .../upstream.git: the first sync fails.
	_, _, err := env.be.CreateUpstreamRepository(ctx, "partial", nil, CreateUpstreamRepoRequest{Upstream: "acme/missing"})
	var partial *PartialUpstreamCreateError
	if !errors.As(err, &partial) {
		t.Fatalf("err = %v, want PartialUpstreamCreateError", err)
	}
	for _, s := range []string{"acme/missing", "was created on GitHub", "not deleted", "combine repos import partial --upstream https://github.com/acme/missing.git"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not say %q", err, s)
		}
	}
	if len(env.forge.Created()) != 1 {
		t.Errorf("forge created %d repos, want 1", len(env.forge.Created()))
	}
	if _, err := os.Stat(repoPath(env.be, "partial")); !os.IsNotExist(err) {
		t.Errorf("partial local repo left on disk: %v", err)
	}
	if _, err := env.st.GetRepoByName(ctx, "partial"); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("partial repo stored: %v", err)
	}
}
