package hook

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// Pushes over SSH and HTTP both end here, where the branches are known.
func TestPreReceiveProjectTeam(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := domain.WithStoreContext(t.Context(), st)
	doc, err := os.ReadFile("../../../docs/policy/team-access.hujson")
	if err != nil {
		t.Fatal(err)
	}
	pol, err := policy.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DataPath: t.TempDir(), Hive: config.HiveConfig{URL: "https://hive.example"}}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for _, name := range []string{"org/app", "org/empty"} {
		if err := st.CreateRepo(ctx, &domain.Repo{Name: name, ProjectID: "prj_1"}); err != nil {
			t.Fatal(err)
		}
		git("init", "-q", "--bare", "-b", "trunk", filepath.Join(cfg.DataPath, "repos", name+".git"))
	}
	work := t.TempDir()
	git("init", "-q", "-b", "trunk", work)
	git("-C", work, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "one")
	git("-C", work, "push", "-q", filepath.Join(cfg.DataPath, "repos", "org", "app.git"), "trunk")

	push := func(who, repo string, refs ...string) bool {
		t.Setenv("COMBINE_USERNAME", who)
		t.Setenv("COMBINE_AUTH_SUBJECT", who)
		t.Setenv("COMBINE_AUTH_SCOPES", "")
		t.Setenv("COMBINE_AUTH_PRINCIPAL_KIND", domain.PrincipalAgent)
		t.Setenv("COMBINE_AUTH_PRINCIPAL_ID", who)
		var args []hooks.HookArg
		for _, ref := range refs {
			args = append(args, hooks.HookArg{RefName: ref})
		}
		return enforcePreReceivePolicy(ctx, cfg, repo, args, io.Discard) == nil
	}
	teams := func(age time.Duration, owner string) {
		t.Helper()
		list := []domain.Team{
			{ID: "t1", Slug: "eng", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "bot"}}}},
			{ID: "t2", Slug: "ops", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "other"}}}},
		}
		for i := range list {
			list[i].Projects = []domain.TeamProject{}
			if list[i].Slug == owner {
				list[i].Projects = []domain.TeamProject{{ID: "prj_1"}}
			}
		}
		if err := st.ReplaceTeamDirectory(ctx, "e", list, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}

	teams(time.Minute, "eng")
	for _, c := range []struct {
		who, repo string
		refs      []string
		want      bool
	}{
		{"bot", "org/app", []string{"refs/heads/feat/x"}, true},
		{"bot", "org/app", []string{"refs/heads/main"}, true}, // not the default branch here
		{"bot", "org/app", []string{"refs/heads/trunk"}, false},
		{"bot", "org/app", []string{"refs/heads/feat/x", "refs/heads/trunk"}, false},
		{"bot", "org/app", []string{"refs/tags/v1"}, false},
		{"bot", "org/app", []string{"HEAD"}, false},
		{"bot", "org/empty", []string{"refs/heads/feat/x"}, false},
		{"bot", "org/other", []string{"refs/heads/feat/x"}, false},
		{"other", "org/app", []string{"refs/heads/feat/x"}, false},
	} {
		if got := push(c.who, c.repo, c.refs...); got != c.want {
			t.Errorf("%s pushes %v to %s: %v, want %v", c.who, c.refs, c.repo, got, c.want)
		}
	}
	const feat = "refs/heads/feat/x"
	teams(time.Minute, "ops")
	if push("bot", "org/app", feat) || !push("other", "org/app", feat) {
		t.Error("access did not follow the project to the other team")
	}
	teams(time.Minute, "")
	if push("bot", "org/app", feat) || push("other", "org/app", feat) {
		t.Error("access through a deleted project")
	}
	teams(48*time.Hour, "eng")
	if push("bot", "org/app", feat) {
		t.Error("access through an old copy of the teams")
	}
}
