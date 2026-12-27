package fake_test

import (
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

var (
	repo    = domain.ForgeRepoRef{Host: "forge.test", Owner: "acme", Name: "app"}
	missing = domain.ForgeRepoRef{Host: "forge.test", Owner: "acme", Name: "missing"}
	fork    = domain.ForgeRepoRef{Host: "forge.test", Owner: "contributor", Name: "app"}
	newRepo = domain.ForgeRepoRef{Host: "forge.test", Owner: "acme", Name: "new"}
)

func harness(opts ...fake.Option) forgetest.Harness {
	newForge := func(extra ...fake.Option) func(t *testing.T) domain.Forge {
		return func(*testing.T) domain.Forge {
			f := fake.New(append(append([]fake.Option{}, opts...), extra...)...)
			f.Put(repo, forgetest.FixtureSettings(), forgetest.FixtureRules())
			for branch, checks := range forgetest.FixtureProtection() {
				f.ProtectBranch(repo, branch, checks...)
			}
			f.SetID(repo, "1")
			f.Put(fork, forgetest.FixtureSettings(), nil)
			f.Change(fork, func(r *domain.ForgeRepoInfo) { r.ForkOf = []string{"1"} })
			return f
		}
	}
	return forgetest.Harness{
		Admin:      newForge(),
		Restricted: newForge(fake.WithoutBypassVisibility()),
		Repo:       repo,
		Missing:    missing,
		Fork:       fork,
		Creatable:  newRepo,
	}
}

func TestConformance(t *testing.T) {
	forgetest.Run(t, harness())
}

// A read-only fake exercises the suite's ErrUnsupported checks.
func TestConformanceReadOnly(t *testing.T) {
	forgetest.Run(t, harness(fake.WithCapabilities(domain.ForgeCapabilities{
		ReadSettings: true, ReadBranchRules: true,
		SettingFields:    domain.ForgeRepoSettingFields,
		BranchRuleFields: domain.ForgeBranchRuleFields,
	})))
}

// A forge that cannot express linear history refuses rules that set it.
func TestConformanceMissingField(t *testing.T) {
	forgetest.Run(t, harness(fake.WithCapabilities(domain.ForgeCapabilities{
		ReadSettings: true, WriteSettings: true, ReadBranchRules: true, WriteBranchRules: true,
		SettingFields:    domain.ForgeRepoSettingFields,
		BranchRuleFields: domain.ForgeBranchRuleFields[:6],
	})))
}

func TestPRConformance(t *testing.T) {
	newForge := func() *fake.Forge {
		f := fake.New()
		f.Put(repo, forgetest.FixtureSettings(), forgetest.FixtureRules())
		f.SetID(repo, "1")
		for _, pr := range forgetest.FixturePRs(repo) {
			f.PutPR(repo, pr)
		}
		f.PutPRFiles(repo, forgetest.PROpen, forgetest.FixturePRFiles())
		f.Put(fork, forgetest.FixtureSettings(), nil)
		f.SetID(fork, "2")
		f.SetBranchHead(fork, forgetest.ForkBranch, forgetest.PRHeadSHA)
		return f
	}
	forgetest.RunPRs(t, forgetest.PRHarness{
		New: func(*testing.T) domain.ForgePRs { return newForge() },
		NewEvents: func(t *testing.T) (domain.ForgePRs, domain.ForgeEvents) {
			f := newForge()
			events, err := fake.Adapter{Forge: f}.NewEvents(domain.ForgeEnv{})
			if err != nil {
				t.Fatal(err)
			}
			return f, events
		},
		Repo:    repo,
		Missing: missing,
		Fork:    fork,
		RepoID:  "1",
		ForkID:  "2",
	})
}

func TestIssueConformance(t *testing.T) {
	newForge := func(*testing.T) *fake.Forge {
		f := fake.New()
		f.Put(repo, forgetest.FixtureSettings(), forgetest.FixtureRules())
		for _, issue := range forgetest.FixtureIssues(repo) {
			f.PutIssue(repo, issue)
		}
		f.PutPR(repo, domain.ForgePR{Number: forgetest.IssuePR, State: domain.ForgePRStateOpen})
		return f
	}
	forgetest.RunIssues(t, forgetest.IssueHarness{
		New: func(t *testing.T) domain.ForgeIssues { return newForge(t) },
		ReadOnly: func(t *testing.T) domain.ForgeIssues {
			f := newForge(t)
			f.DenyIssues(repo, false, true)
			return f
		},
		Repo:    repo,
		Missing: missing,
	})
}
