package forgetest

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Head commits of the fixture pull requests.
const (
	PRHeadSHA      = "1111111111111111111111111111111111111111"
	PRBaseSHA      = "2222222222222222222222222222222222222222"
	PRMergedSHA    = "3333333333333333333333333333333333333333"
	PRMergeCommit  = "4444444444444444444444444444444444444444"
	PROtherHeadSHA = "5555555555555555555555555555555555555555"
)

// Numbers of the fixture pull requests.
const (
	PROpen   = 1 // open, from branch feature/a of the repository
	PRDraft  = 2 // open draft
	PRClosed = 3 // closed without merging
	PRMerged = 4 // merged as PRMergeCommit
	PRFork   = 5 // open, from a fork
)

// FixturePRs are the pull requests every pull request harness arranges on
// Repo, whose owner/name is repo.
func FixturePRs(repo domain.ForgeRepoRef) []domain.ForgePR {
	self := repo.Owner + "/" + repo.Name
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	merged := at.Add(time.Hour)
	pr := func(n int, title, state, branch, head, headRepo string) domain.ForgePR {
		return domain.ForgePR{
			Number: n, Title: title, Body: "Body of " + title, State: state, Author: "octocat", AuthorAssociation: "MEMBER",
			SourceBranch: branch, TargetBranch: "main", HeadSHA: head, BaseSHA: PRBaseSHA, HeadRepo: headRepo,
			URL: "https://" + repo.Host + "/" + self + "/pull/" + strconv.Itoa(n), CreatedAt: at, UpdatedAt: at,
		}
	}
	draft := pr(PRDraft, "Draft", domain.ForgePRStateOpen, "feature/draft", PROtherHeadSHA, self)
	draft.Draft = true
	done := pr(PRMerged, "Merged", domain.ForgePRStateClosed, "feature/merged", PRMergedSHA, self)
	done.Merged, done.MergeSHA, done.MergedAt = true, PRMergeCommit, &merged
	fork := pr(PRFork, "From a fork", domain.ForgePRStateOpen, "main", PROtherHeadSHA, "contributor/"+repo.Name)
	fork.AuthorAssociation = "CONTRIBUTOR"
	return []domain.ForgePR{
		pr(PROpen, "Open", domain.ForgePRStateOpen, "feature/a", PRHeadSHA, self),
		draft,
		pr(PRClosed, "Closed", domain.ForgePRStateClosed, "feature/closed", PROtherHeadSHA, self),
		done,
		fork,
	}
}

// PRHarness gives the pull request suite forges whose repository Repo holds
// FixturePRs.
type PRHarness struct {
	// New returns a forge in the fixture state.
	New func(t *testing.T) domain.ForgePRs
	// Repo holds the fixture; Missing does not exist.
	Repo, Missing domain.ForgeRepoRef
}

// RunPRs is the conformance suite of domain.ForgePRs adapters.
func RunPRs(t *testing.T, h PRHarness) {
	t.Run("Get", func(t *testing.T) {
		f := h.New(t)
		got, err := f.GetPullRequest(t.Context(), h.Repo, PROpen)
		if err != nil {
			t.Fatal(err)
		}
		if got.Number != PROpen || got.State != domain.ForgePRStateOpen || got.Merged || got.HeadSHA != PRHeadSHA ||
			got.SourceBranch != "feature/a" || got.TargetBranch != "main" || got.HeadRepo != h.Repo.Owner+"/"+h.Repo.Name || got.MergeSHA != "" {
			t.Errorf("open PR = %s", asJSON(t, got))
		}
		merged, err := f.GetPullRequest(t.Context(), h.Repo, PRMerged)
		if err != nil {
			t.Fatal(err)
		}
		if !merged.Merged || merged.MergeSHA != PRMergeCommit || merged.MergedAt == nil || merged.State != domain.ForgePRStateClosed {
			t.Errorf("merged PR = %s", asJSON(t, merged))
		}
		if _, err := f.GetPullRequest(t.Context(), h.Repo, 999); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("unknown PR = %v, want ErrForgeNotFound", err)
		}
		if _, err := f.GetPullRequest(t.Context(), h.Missing, PROpen); err == nil {
			t.Error("PR of a missing repo succeeded")
		}
	})

	t.Run("List", func(t *testing.T) {
		f := h.New(t)
		numbers := func(state string) []int {
			t.Helper()
			prs, err := f.ListPullRequests(t.Context(), h.Repo, domain.ForgePRListOptions{State: state})
			if err != nil {
				t.Fatal(err)
			}
			var out []int
			for _, pr := range prs {
				out = append(out, pr.Number)
			}
			return out
		}
		for state, want := range map[string][]int{
			"":                        {PRFork, PRDraft, PROpen},
			domain.ForgePRStateOpen:   {PRFork, PRDraft, PROpen},
			domain.ForgePRStateClosed: {PRMerged, PRClosed},
			domain.ForgePRStateAll:    {PRFork, PRMerged, PRClosed, PRDraft, PROpen},
		} {
			if got := numbers(state); !slices.Equal(got, want) {
				t.Errorf("list %q = %v, want %v", state, got, want)
			}
		}
	})

	t.Run("Review", func(t *testing.T) {
		f := h.New(t)
		got, err := f.ReviewPullRequest(t.Context(), h.Repo, PROpen, domain.ForgePRReviewRequest{Event: domain.ForgePRReviewApprove, HeadSHA: PRHeadSHA})
		if err != nil {
			t.Fatal(err)
		}
		if got.ID == 0 || got.State != "APPROVED" || got.HeadSHA != PRHeadSHA {
			t.Errorf("review = %s", asJSON(t, got))
		}
		got, err = f.ReviewPullRequest(t.Context(), h.Repo, PROpen, domain.ForgePRReviewRequest{Event: domain.ForgePRReviewRequestChanges, Body: "Please fix"})
		if err != nil {
			t.Fatal(err)
		}
		if got.State != "CHANGES_REQUESTED" || got.Body != "Please fix" {
			t.Errorf("review = %s", asJSON(t, got))
		}
		if _, err := f.ReviewPullRequest(t.Context(), h.Repo, 999, domain.ForgePRReviewRequest{Event: domain.ForgePRReviewApprove}); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("review of unknown PR = %v", err)
		}
	})

	t.Run("Merge", func(t *testing.T) {
		f := h.New(t)
		req := domain.ForgePRMergeRequest{HeadSHA: PROtherHeadSHA, MergeMethod: domain.MergeMethodMerge}
		var mismatch *domain.ForgePRHeadMismatchError
		if _, err := f.MergePullRequest(t.Context(), h.Repo, PROpen, req); !errors.As(err, &mismatch) || mismatch.Actual != PRHeadSHA {
			t.Errorf("merge at the wrong head = %v, want head mismatch naming %s", err, PRHeadSHA)
		}
		if _, err := f.MergePullRequest(t.Context(), h.Repo, PRDraft, domain.ForgePRMergeRequest{HeadSHA: PROtherHeadSHA}); !errors.Is(err, domain.ErrForgePRNotMergeable) {
			t.Errorf("merge of a draft = %v, want ErrForgePRNotMergeable", err)
		}
		if _, err := f.MergePullRequest(t.Context(), h.Repo, PRClosed, domain.ForgePRMergeRequest{HeadSHA: PROtherHeadSHA}); !errors.Is(err, domain.ErrForgePRNotMergeable) {
			t.Errorf("merge of a closed PR = %v, want ErrForgePRNotMergeable", err)
		}
		var already *domain.ForgePRAlreadyMergedError
		if _, err := f.MergePullRequest(t.Context(), h.Repo, PRMerged, domain.ForgePRMergeRequest{HeadSHA: PRMergedSHA}); !errors.As(err, &already) || already.MergeSHA != PRMergeCommit {
			t.Errorf("merge of a merged PR = %v, want already merged as %s", err, PRMergeCommit)
		}

		req.HeadSHA = PRHeadSHA
		res, err := f.MergePullRequest(t.Context(), h.Repo, PROpen, req)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Merged || res.SHA == "" {
			t.Errorf("merge = %s", asJSON(t, res))
		}
		got, err := f.GetPullRequest(t.Context(), h.Repo, PROpen)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Merged || got.MergeSHA != res.SHA || got.State != domain.ForgePRStateClosed {
			t.Errorf("PR after merge = %s", asJSON(t, got))
		}
		if _, err := f.MergePullRequest(t.Context(), h.Repo, PROpen, req); !errors.As(err, &already) || already.MergeSHA != res.SHA {
			t.Errorf("second merge = %v, want already merged", err)
		}
	})

	t.Run("Close", func(t *testing.T) {
		f := h.New(t)
		got, err := f.ClosePullRequest(t.Context(), h.Repo, PROpen, domain.ForgePRCloseRequest{Comment: "Superseded"})
		if err != nil {
			t.Fatal(err)
		}
		if got.State != domain.ForgePRStateClosed || got.Merged {
			t.Errorf("closed PR = %s", asJSON(t, got))
		}
		if _, err := f.ClosePullRequest(t.Context(), h.Repo, 999, domain.ForgePRCloseRequest{}); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("close of unknown PR = %v", err)
		}
	})

	t.Run("DeleteBranch", func(t *testing.T) {
		f := h.New(t)
		if err := f.DeleteBranch(t.Context(), h.Repo, "feature/a"); err != nil {
			t.Fatal(err)
		}
		if err := f.DeleteBranch(t.Context(), h.Repo, "feature/a"); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("deleting a deleted branch = %v, want ErrForgeNotFound", err)
		}
	})
}
