package backend

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/tests/testports"
	"github.com/Work-Fort/Combine/tests/teststore"
)

func asPerson(ctx context.Context) context.Context {
	return domain.WithCaller(ctx, domain.Caller{Subject: "sub-1", AuthMethod: domain.AuthMethodOIDC, Type: domain.IdentityTypeUser})
}

func asAgent(ctx context.Context) context.Context {
	return domain.WithCaller(ctx, domain.Caller{Subject: "lead-1", Username: "lead-1", AuthMethod: "mtls", Type: domain.IdentityTypeAgent})
}

func setCeiling(t *testing.T, d *Backend, name string, c domain.MergeCeiling) {
	t.Helper()
	repo, err := d.store.GetRepoByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetMergeCeiling(t.Context(), repo.ID, c, repo.MergeCeilingRevision); err != nil {
		t.Fatal(err)
	}
}

// branchWriters are the calls and Git commands that change a branch, here or on
// the upstream, or make another one the default branch.
var branchWriters = []string{
	"UpdateRefCAS", "DeleteRefCAS", "MergeBranches", "SquashBranches", "RebaseBranches", "MergePullRequest", "DeleteBranch",
	"SymbolicRef", "SetDefaultBranch", "EnsureDefaultBranch", "FetchMirror", "FetchUpstream", "PushUpstream", "DeleteUpstreamBranch", "ApplySettings", "WriteForgeOperation", `"push"`, `"update-ref"`, `"symbolic-ref"`, `"fetch"`,
}

// uncheckedWriters are the functions that change a branch without asking the
// merge ceiling. Add one only if what it does isn't a merge, a push or a publish.
var uncheckedWriters = map[string]string{
	"internal/app/backend/upstream.go:syncByServer":    "the sync from the upstream",
	"internal/domain/git_ports.go:FetchUpstreamArgs":   "runs nothing: the arguments for the sync from the upstream",
	"internal/domain/git_ports.go:PushUpstreamArgs":    "runs nothing: the arguments for PublishByGrant, which checks",
	"internal/domain/forge_applier.go:write":           "offline: nothing calls it yet. What does must ask first, since a plan can change the default branch",
	"internal/app/backend/upstream.go:syncRepoLocked":  "the sync from the upstream",
	"internal/app/backend/upstream.go:initTrackedRepo": "sets HEAD of a repository that is being created",
	"internal/app/backend/mirror.go:UpdateMirror":      "the sync of a mirror",
	// EnsureDefaultBranch sets HEAD when no default branch exists.
	"internal/app/backend/git_server.go:EnsureDefaultBranch":      "for the two below",
	"internal/infra/httpapi/git.go:serviceRpc":                    "after a push that was checked",
	"internal/infra/ssh/cmd/git.go:gitRunE":                       "after a push that was checked",
	"internal/app/provisioning/pushes.go:Begin":                   "sets HEAD of an empty repository, in the hook that checked the push just before",
	"internal/infra/revisionfiles/revisionfiles.go:export":        "in an isolated repository of its own",
	"internal/infra/revisionfiles/revisionfiles.go:Quarantine":    "in an isolated repository of its own",
	"internal/infra/revisionfiles/revisionfiles.go:PromoteImport": "creates a review branch and never moves one; the service refuses main and protected branches",
	"internal/infra/publicgit/publicgit.go:FetchWith":             "fills a repository of an import that nobody can reach yet",
}

// Whatever changes a branch asks the merge ceiling. This fails when a new route
// or job doesn't.
func TestBranchWritersCheckMergeCeiling(t *testing.T) {
	const root = "../../.."
	// These adapters do what they are told; their callers are looked at.
	adapters := []string{"internal/infra/git/", "internal/infra/github/", "internal/infra/forge/", "cmd/cli/", "cmd/mcpbridge/"}
	found := map[string]bool{}
	checked := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, e fs.DirEntry, err error) error {
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if err != nil || e.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") ||
				slices.ContainsFunc(adapters, func(a string) bool { return strings.HasPrefix(rel, a) }) {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				writes, checks := writersIn(fn.Body)
				if len(writes) == 0 {
					continue
				}
				name := rel + ":" + fn.Name.Name
				found[name] = true
				switch {
				case checks:
					checked++
				case uncheckedWriters[name] == "":
					t.Errorf("%s changes a branch (%s) without checkMergeCeiling", name, strings.Join(writes, ", "))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for name := range uncheckedWriters {
		if !found[name] {
			t.Errorf("uncheckedWriters has %s, which changes no branch", name)
		}
	}
	// MergePullRequest, MergeForgePullRequest, PublishBranch, unpublishBranch and
	// the two that delete the branch of a merged pull request.
	if checked < 6 {
		t.Errorf("found %d functions that change a branch and check, want at least 6", checked)
	}
}

// writersIn returns the branch writers that body calls, and whether it asks the
// merge ceiling.
func writersIn(body ast.Node) (writes []string, checks bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if ok {
			sel, isSel := call.Fun.(*ast.SelectorExpr)
			if !isSel {
				return true
			}
			switch name := sel.Sel.Name; {
			case name == "checkMergeCeiling" || name == "CheckMerge":
				checks = true
			case slices.Contains(branchWriters, name):
				writes = append(writes, name)
			}
			return true
		}
		if lit, ok := n.(*ast.BasicLit); ok && slices.Contains(branchWriters, lit.Value) {
			writes = append(writes, lit.Value)
		}
		return true
	})
	return writes, checks
}

func TestCallerIsPerson(t *testing.T) {
	be := &Backend{cfg: BackendConfig{Ports: testports.New(t.TempDir())}}
	ctx := t.Context()
	withPolicy := func(ctx context.Context, team ...domain.Team) context.Context {
		st := teststore.Open(t)
		pol, err := policy.Parse([]byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := policy.Save(ctx, st, pol, 0, "t", ""); err != nil {
			t.Fatal(err)
		}
		if err := st.ReplaceTeamDirectory(ctx, "e", team, time.Now()); err != nil {
			t.Fatal(err)
		}
		return policy.WithProviderContext(ctx, policy.NewProvider(st, nil, policy.Bootstrap{HiveTeams: true}))
	}
	agents := domain.Team{ID: "t1", Slug: "eng", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "sub-1"}}}}
	apiKey := domain.WithCaller(ctx, domain.Caller{
		Subject: "sub-1", AuthMethod: "apikey", Type: domain.IdentityTypeUser, Principal: domain.Principal{Kind: domain.PrincipalUser, ID: "sub-1"},
	})
	for name, c := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"nobody":                 {ctx, false},
		"signed in":              {asPerson(ctx), true},
		"API key of a person":    {apiKey, false},
		"certificate":            {asAgent(ctx), false},
		"an agent of Hive":       {withPolicy(asPerson(ctx), agents), false},
		"signed in, with policy": {withPolicy(asPerson(ctx)), true},
	} {
		if got := be.CallerIsPerson(c.ctx); got != c.want {
			t.Errorf("%s: person = %t", name, got)
		}
	}
	if (&Backend{}).CallerIsPerson(asPerson(ctx)) {
		t.Error("a process without policies takes somebody for a person")
	}
}

func TestPublishBranch_MergeCeiling(t *testing.T) {
	f := newForceFixture(t)
	f.settings(true, true)
	publish := func(ctx context.Context, as string, lease *string, dryRun bool) error {
		_, err := f.be.PublishBranch(ctx, forceRepo, PublishBranchOptions{
			Branch: "feat", UpstreamBranch: as, ForceWithLease: lease, CallerIsAdmin: true, DryRun: dryRun,
			Caller: &domain.Identity{ID: "x", Username: "x"},
		})
		return err
	}
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, domain.ErrMergeCeiling) {
			t.Errorf("%s = %v, want ErrMergeCeiling", what, err)
		}
	}
	agent, person := asAgent(t.Context()), asPerson(t.Context())

	setCeiling(t, f.be, forceRepo, domain.MergeCeilingHuman)
	for _, branch := range []string{"main", "trunk-2", "master"} {
		refused("agent publishes "+branch, publish(agent, branch, nil, false))
		refused("agent force-publishes "+branch, publish(agent, branch, &f.old, false))
		refused("agent dry-runs "+branch, publish(agent, branch, nil, true))
		refused("nobody publishes "+branch, publish(t.Context(), branch, nil, false))
	}
	f.wantUpstream("main", f.old)
	// The upstream's default branch counts, also if it is another one.
	runTestGit(t, f.upstream, "symbolic-ref", "HEAD", "refs/heads/feat")
	refused("agent publishes the upstream's default branch", publish(agent, "feat", &f.old, false))
	runTestGit(t, f.upstream, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := publish(agent, "feat", &f.old, false); err != nil {
		t.Errorf("agent publishes a feature branch: %v", err)
	}
	f.wantUpstream("feat", f.rewrite)
	if err := publish(person, "main", &f.old, false); err != nil {
		t.Errorf("person force-publishes main: %v", err)
	}
	f.wantUpstream("main", f.rewrite)

	for _, c := range []domain.MergeCeiling{domain.MergeCeilingUpstream, 9} {
		setCeiling(t, f.be, forceRepo, c)
		for _, branch := range []string{"main", "new"} {
			refused("person publishes "+branch, publish(person, branch, nil, false))
		}
		_, err := f.be.UnpublishBranch(person, forceRepo, UnpublishBranchOptions{UpstreamBranch: "feat", ExpectedSHA: &f.rewrite})
		refused("person unpublishes", err)
	}
	f.wantUpstream("feat", f.rewrite)
}

// The sync goes on under every ceiling, but only a person can say from where.
func TestSync_MergeCeiling(t *testing.T) {
	for _, c := range []domain.MergeCeiling{domain.MergeCeilingHuman, domain.MergeCeilingUpstream, 9} {
		f := newForceFixture(t)
		r, err := f.be.OpenRepo(forceRepo)
		if err != nil {
			t.Fatal(err)
		}
		// Combine is behind the upstream.
		for _, b := range []string{"main", "trunk-2"} {
			runTestGit(t, repoDir(r), "update-ref", "refs/heads/"+b, f.old+"~1")
		}
		setCeiling(t, f.be, forceRepo, c)
		if _, err := f.be.SyncUpstream(asAgent(t.Context()), forceRepo, SyncOptions{}); err != nil {
			t.Fatalf("ceiling %d: sync: %v", c, err)
		}
		if got := runTestGit(t, repoDir(r), "rev-parse", "main"); got != f.old {
			t.Errorf("ceiling %d: main is at %s after the sync, want %s", c, got, f.old)
		}

		url, mode := "", domain.UpstreamSyncManual
		if _, err := f.be.UpdateRepoUpstream(asAgent(t.Context()), forceRepo, UpdateUpstreamRequest{UpstreamURL: &url}); !errors.Is(err, domain.ErrMergeCeiling) {
			t.Errorf("ceiling %d: agent changes the upstream: %v", c, err)
		}
		if _, err := f.be.UpdateRepoUpstream(asAgent(t.Context()), forceRepo, UpdateUpstreamRequest{SyncMode: &mode}); err != nil {
			t.Errorf("ceiling %d: agent changes the sync mode: %v", c, err)
		}
		if _, err := f.be.UpdateRepoUpstream(asPerson(t.Context()), forceRepo, UpdateUpstreamRequest{UpstreamURL: &url}); err != nil {
			t.Errorf("ceiling %d: person changes the upstream: %v", c, err)
		}
	}
}

func TestForgePRMerge_MergeCeiling(t *testing.T) {
	e, x, _ := newLocalPREnv(t, nil)
	head := x.ref("refs/heads/feature/a")
	merge := func(ctx context.Context, n int) error {
		_, err := e.be.MergeForgePullRequest(ctx, "org/app", n, ForgePRMergeInput{HeadSHA: head, DeleteBranch: true}, bot, e.allow("pr:merge"))
		return err
	}
	into := func(n int, target string) {
		setPRHead(e, n, head, func(pr *domain.ForgePR) { pr.TargetBranch = target })
	}
	agent, person := asAgent(t.Context()), asPerson(t.Context())

	setCeiling(t, e.be, "org/app", domain.MergeCeilingHuman)
	if err := merge(agent, forgetest.PROpen); !errors.Is(err, domain.ErrMergeCeiling) {
		t.Errorf("agent merges into main: %v", err)
	}
	// The default branch of the upstream counts, also if Combine has another one.
	settings := forgetest.FixtureSettings()
	develop := "develop"
	settings.DefaultBranch = &develop
	e.f.Put(prRef, settings, forgetest.FixtureRules())
	setPRHead(e, forgetest.PROpen, head, nil)
	into(71, develop)
	if err := merge(agent, 71); !errors.Is(err, domain.ErrMergeCeiling) {
		t.Errorf("agent merges into the upstream's default branch: %v", err)
	}
	into(72, "integ/x")
	if err := merge(agent, 72); err != nil {
		t.Errorf("agent merges into another branch: %v", err)
	}

	for _, c := range []domain.MergeCeiling{domain.MergeCeilingUpstream, 9} {
		setCeiling(t, e.be, "org/app", c)
		into(73, "integ/x")
		for _, n := range []int{forgetest.PROpen, 73} {
			if err := merge(person, n); !errors.Is(err, domain.ErrMergeCeiling) {
				t.Errorf("ceiling %d: person merges #%d: %v", c, n, err)
			}
		}
	}
	if got := len(e.f.PRMerges(prRef, forgetest.PROpen)); got != 0 {
		t.Errorf("%d merges reached the forge", got)
	}
	setCeiling(t, e.be, "org/app", domain.MergeCeilingHuman)
	if err := merge(person, forgetest.PROpen); err != nil {
		t.Errorf("person merges into main: %v", err)
	}
}
