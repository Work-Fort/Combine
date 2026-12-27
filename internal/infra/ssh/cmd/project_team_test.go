package cmd

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	git "github.com/Work-Fort/Combine/internal/infra/gitutil"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestGitCommandsForProjectTeam(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	cfg := config.DefaultConfig()
	cfg.DataPath = t.TempDir()
	repoDir := cfg.DataPath + "/repos"
	be := backend.New(ctx, st, backend.BackendConfig{Ports: testports.WithRepos(cfg.DataPath, repoDir), DataDir: cfg.DataPath}, log.New(io.Discard))
	pol, err := policy.Parse([]byte(`{"combine": [{"principals": ["*"], "grants": [
		{"permission": "combine:repo:read", "scope": {"repo": "self"}},
		{"permission": "combine:repo:write", "scope": {"repo": "self", "branch": "!~DEFAULT_BRANCH"}},
		{"permission": "combine:repo:create", "scope": {"repo": "self"}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	for name, project := range map[string]string{"org/app": "prj_1", "org/free": ""} {
		if _, err := be.CreateRepository(ctx, name, nil, domain.RepoOptions{ProjectID: project}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ReplaceTeamDirectory(ctx, "e", []domain.Team{{
		ID: "t1", Slug: "eng", Projects: []domain.TeamProject{{ID: "prj_1"}},
		Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "bot"}}},
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx = policy.WithProviderContext(ctx, policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true, RepoDir: repoDir}))
	ctx = log.WithContext(backend.WithContext(domain.WithStoreContext(config.WithContext(ctx, cfg), st), be), log.New(io.Discard))

	// allowed reports whether the command gets past the checks. It has no input,
	// so Git itself fails after them.
	allowed := func(who, service, repo string) bool {
		c := GitUploadPackCommand()
		if service == "git-receive-pack" {
			c = GitReceivePackCommand()
		}
		c.SetContext(auth.ContextWithIdentity(ctx, auth.Identity{Subject: who, Username: who, AuthMethod: "ssh", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: who}}))
		c.SetArgs([]string{repo})
		c.SetIn(strings.NewReader("0000"))
		c.SetOut(io.Discard)
		c.SetErr(io.Discard)
		c.SilenceErrors, c.SilenceUsage = true, true
		return !errors.Is(c.Execute(), git.ErrNotAuthed)
	}
	for _, c := range []struct {
		who, service, repo string
		want               bool
	}{
		{"bot", "git-upload-pack", "org/app.git", true},
		{"bot", "git-receive-pack", "org/app.git", true},
		{"bot", "git-upload-pack", "x/../org/app", true}, // the same repository
		{"bot", "git-upload-pack", "org/free", false},
		{"bot", "git-upload-pack", "org/app/../free", false},
		{"bot", "git-receive-pack", "org/free", false},
		{"bot", "git-receive-pack", "org/new", false}, // a push creates only with repo:admin
		{"other", "git-upload-pack", "org/app", false},
		{"other", "git-receive-pack", "org/app", false},
	} {
		if got := allowed(c.who, c.service, c.repo); got != c.want {
			t.Errorf("%s %s %s: allowed %v, want %v", c.who, c.service, c.repo, got, c.want)
		}
	}
	if _, err := st.GetRepoByName(ctx, "org/new"); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("a refused push created a repository: %v", err)
	}
}
