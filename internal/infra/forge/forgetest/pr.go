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

// FixturePRFiles are the files of PROpen every pull request harness
// arranges: a modification, a rename without changes, a binary file and a
// deletion.
func FixturePRFiles() []domain.ForgePRFile {
	return []domain.ForgePRFile{
		{
			Path: "main.go", Status: domain.DiffStatusModified, Additions: 2, Deletions: 1, SHA: PRHeadSHA,
			Patch: "@@ -1,3 +1,4 @@ package main\n line1\n-old\n+new\n+added\n line3",
		},
		{Path: "docs/new.md", OldPath: "docs/old.md", Status: domain.DiffStatusRenamed, SHA: PRBaseSHA},
		{Path: "logo.png", Status: domain.DiffStatusModified, SHA: PROtherHeadSHA},
		{Path: "gone.txt", Status: domain.DiffStatusDeleted, Deletions: 1, Patch: "@@ -1 +0,0 @@\n-bye\n\\ No newline at end of file"},
	}
}

// CheckPRDiff checks a whole-diff of FixturePRFiles.
func CheckPRDiff(t *testing.T, d *domain.StructuredDiff) {
	t.Helper()
	if d.Truncated || d.TotalFiles != 4 || len(d.Files) != 4 {
		t.Fatalf("diff = %s", asJSON(t, d))
	}
	mod := d.Files[0]
	if mod.Path != "main.go" || mod.Status != domain.DiffStatusModified || mod.Additions != 2 || mod.Deletions != 1 ||
		mod.IsBinary || mod.IsTruncated || len(mod.Hunks) != 1 {
		t.Fatalf("main.go = %s", asJSON(t, mod))
	}
	h := mod.Hunks[0]
	want := []domain.DiffLine{
		{Type: domain.DiffLineContext, OldLine: 1, NewLine: 1, Content: "line1"},
		{Type: domain.DiffLineDel, OldLine: 2, Content: "old"},
		{Type: domain.DiffLineAdd, NewLine: 2, Content: "new"},
		{Type: domain.DiffLineAdd, NewLine: 3, Content: "added"},
		{Type: domain.DiffLineContext, OldLine: 3, NewLine: 4, Content: "line3"},
	}
	if h.Header != "@@ -1,3 +1,4 @@ package main" || h.OldStart != 1 || h.OldLines != 3 || h.NewStart != 1 || h.NewLines != 4 ||
		!slices.Equal(h.Lines, want) {
		t.Errorf("main.go hunk = %s", asJSON(t, h))
	}
	if r := d.Files[1]; r.Path != "docs/new.md" || r.OldPath != "docs/old.md" || r.Status != domain.DiffStatusRenamed || len(r.Hunks) != 0 {
		t.Errorf("rename = %s", asJSON(t, r))
	}
	if b := d.Files[2]; b.Path != "logo.png" || !b.IsBinary || len(b.Hunks) != 0 {
		t.Errorf("binary = %s", asJSON(t, b))
	}
	del := d.Files[3]
	if del.Path != "gone.txt" || del.Status != domain.DiffStatusDeleted || del.Deletions != 1 || len(del.Hunks) != 1 ||
		!slices.Equal(del.Hunks[0].Lines, []domain.DiffLine{{Type: domain.DiffLineDel, OldLine: 1, Content: "bye"}}) {
		t.Errorf("deletion = %s", asJSON(t, del))
	}
}

// PRHarness gives the pull request suite forges whose repository Repo holds
// FixturePRs, PROpen with FixturePRFiles.
type PRHarness struct {
	// New returns a forge in the fixture state.
	New func(t *testing.T) domain.ForgePRs
	// Repo holds the fixture; Missing does not exist.
	Repo, Missing domain.ForgeRepoRef
	// Fork is a fork of Repo by another owner, with the branch ForkBranch at PRHeadSHA.
	Fork domain.ForgeRepoRef
	// RepoID and ForkID are their IDs.
	RepoID, ForkID string
	// NewEvents returns New and the events of the same forge.
	NewEvents func(t *testing.T) (domain.ForgePRs, domain.ForgeEvents)
}

// ForkBranch is a branch that only the fork has.
const ForkBranch = "wi-1-change"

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

	t.Run("Create", func(t *testing.T) {
		f := h.New(t)
		req := domain.ForgePRCreateRequest{Title: "Fix retry logic", Body: "Two lines.\n\nOf text.", Head: "feature/draft", Base: "release/1"}
		if sha, err := f.BranchHead(t.Context(), h.Repo, req.Head); err != nil || sha != PROtherHeadSHA {
			t.Errorf("head of %s = %s, %v, want %s", req.Head, sha, err, PROtherHeadSHA)
		}
		if _, err := f.BranchHead(t.Context(), h.Repo, "feature"); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("head of a branch that is only the start of others = %v, want ErrForgeNotFound", err)
		}
		pr, err := f.CreatePullRequest(t.Context(), h.Repo, req)
		if err != nil {
			t.Fatal(err)
		}
		if pr.Number == 0 || pr.Title != req.Title || pr.Body != req.Body || pr.State != domain.ForgePRStateOpen || pr.Merged ||
			pr.SourceBranch != req.Head || pr.TargetBranch != req.Base || pr.HeadSHA != PROtherHeadSHA || pr.HeadRepo != h.Repo.Owner+"/"+h.Repo.Name || pr.URL == "" {
			t.Errorf("new PR = %s", asJSON(t, pr))
		}
		// That is how it is found again after a lost answer.
		list, err := f.ListPullRequests(t.Context(), h.Repo, domain.ForgePRListOptions{State: domain.ForgePRStateAll, Head: req.Head, Base: req.Base})
		if err != nil || len(list) != 1 || list[0].Number != pr.Number {
			t.Errorf("PRs between the branches = %s, %v", asJSON(t, list), err)
		}
		if _, err := f.CreatePullRequest(t.Context(), h.Repo, req); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
			t.Errorf("second PR between the branches = %v, want ErrInvalidForgePRRequest", err)
		}
		if _, err := f.CreatePullRequest(t.Context(), h.Repo, domain.ForgePRCreateRequest{Head: "a", Base: "b"}); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
			t.Errorf("PR without a title = %v, want ErrInvalidForgePRRequest", err)
		}
	})

	t.Run("Create from a fork", func(t *testing.T) {
		f, events := h.NewEvents(t)
		req := domain.ForgePRCreateRequest{Title: "Fix", Head: ForkBranch, Base: "main"}
		if _, err := f.CreatePullRequest(t.Context(), h.Repo, req); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
			t.Errorf("a branch that only the fork has = %v, want ErrInvalidForgePRRequest", err)
		}
		req.HeadRepo = h.Fork
		pr, err := f.CreatePullRequest(t.Context(), h.Repo, req)
		if err != nil {
			t.Fatal(err)
		}
		if pr.HeadRepo != h.Fork.Owner+"/"+h.Fork.Name || pr.SourceBranch != ForkBranch || pr.TargetBranch != "main" || pr.HeadSHA != PRHeadSHA {
			t.Errorf("new PR = %s", asJSON(t, pr))
		}
		opts := domain.ForgePRListOptions{Head: ForkBranch, Base: "main", HeadRepo: h.Fork}
		if list, err := f.ListPullRequests(t.Context(), h.Repo, opts); err != nil || len(list) != 1 || list[0].Number != pr.Number {
			t.Errorf("PRs from the fork = %s, %v", asJSON(t, list), err)
		}
		opts.HeadRepo = domain.ForgeRepoRef{}
		if list, err := f.ListPullRequests(t.Context(), h.Repo, opts); err != nil || len(list) != 0 {
			t.Errorf("PRs from the repository itself = %s, %v", asJSON(t, list), err)
		}

		r, err := events.Open(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.GetPullRequest(t.Context(), int64(pr.Number), domain.ForgeValidator{})
		if err != nil || got.NotModified || len(got.Entries) != 1 {
			t.Fatalf("event = %s, %v", asJSON(t, got), err)
		}
		if e := got.Entries[0]; e.Number != int64(pr.Number) || e.HeadRepoID != h.ForkID || e.BaseRepoID != h.RepoID || e.HeadSHA != PRHeadSHA || e.State != domain.ForgePRStateOpen {
			t.Errorf("event = %s", asJSON(t, e))
		}
		if again, err := r.GetPullRequest(t.Context(), int64(pr.Number), got.Validator); err != nil || !again.NotModified || len(again.Entries) != 0 {
			t.Errorf("without a change = %s, %v", asJSON(t, again), err)
		}
		if merged, err := r.GetPullRequest(t.Context(), PRMerged, got.Validator); err != nil || len(merged.Entries) != 1 || merged.Entries[0].MergedAt == nil || merged.Entries[0].MergeSHA != PRMergeCommit {
			t.Errorf("merged = %s, %v", asJSON(t, merged), err)
		}
	})

	t.Run("Reviews", func(t *testing.T) {
		f := h.New(t)
		if _, err := f.ReviewPullRequest(t.Context(), h.Repo, PROpen, domain.ForgePRReviewRequest{Event: domain.ForgePRReviewApprove, HeadSHA: PRHeadSHA}); err != nil {
			t.Fatal(err)
		}
		got, err := f.ListPullRequestReviews(t.Context(), h.Repo, PROpen)
		if err != nil || len(got) != 1 || got[0].State != domain.ForgePRReviewApproved || got[0].HeadSHA != PRHeadSHA || got[0].Author == "" || !got[0].Trusted {
			t.Errorf("reviews = %s, %v", asJSON(t, got), err)
		}
		if _, err := f.ListPullRequestReviews(t.Context(), h.Repo, 999); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("reviews of unknown PR = %v, want ErrForgeNotFound", err)
		}
	})

	t.Run("Diff", func(t *testing.T) {
		f := h.New(t)
		d, err := f.GetPullRequestDiff(t.Context(), h.Repo, PROpen, domain.DefaultDiffLimits(""))
		if err != nil {
			t.Fatal(err)
		}
		CheckPRDiff(t, d)
		one, err := f.GetPullRequestDiff(t.Context(), h.Repo, PROpen, domain.FullFileDiffLimits("docs/old.md"))
		if err != nil {
			t.Fatal(err)
		}
		if one.TotalFiles != 1 || len(one.Files) != 1 || one.Files[0].Path != "docs/new.md" {
			t.Errorf("diff of docs/old.md = %s", asJSON(t, one))
		}
		capped := domain.DefaultDiffLimits("")
		capped.MaxFileLines = 2
		d, err = f.GetPullRequestDiff(t.Context(), h.Repo, PROpen, capped)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Truncated || !d.Files[0].IsTruncated || len(d.Files[0].Hunks) != 0 || d.Files[0].Additions != 2 || d.Files[3].IsTruncated {
			t.Errorf("capped diff = %s", asJSON(t, d))
		}
		if _, err := f.GetPullRequestDiff(t.Context(), h.Repo, 999, domain.DefaultDiffLimits("")); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("diff of unknown PR = %v, want ErrForgeNotFound", err)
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

	t.Run("Update", func(t *testing.T) {
		f := h.New(t)
		base, title, empty := "release/1", "New title", ""
		got, err := f.UpdatePullRequest(t.Context(), h.Repo, PROpen, domain.ForgePRUpdate{Base: &base})
		if err != nil {
			t.Fatal(err)
		}
		if got.Number != PROpen || got.TargetBranch != base || got.Title != "Open" || got.Body != "Body of Open" || got.State != domain.ForgePRStateOpen {
			t.Errorf("PR with a new base = %s", asJSON(t, got))
		}
		if _, err := f.UpdatePullRequest(t.Context(), h.Repo, PROpen, domain.ForgePRUpdate{Title: &title, Body: &empty}); err != nil {
			t.Fatal(err)
		}
		got, err = f.GetPullRequest(t.Context(), h.Repo, PROpen)
		if err != nil {
			t.Fatal(err)
		}
		if got.TargetBranch != base || got.Title != title || got.Body != "" {
			t.Errorf("PR after both updates = %s", asJSON(t, got))
		}
		for name, upd := range map[string]domain.ForgePRUpdate{"nothing": {}, "an empty base": {Base: &empty}, "an empty title": {Title: &empty}} {
			if _, err := f.UpdatePullRequest(t.Context(), h.Repo, PROpen, upd); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
				t.Errorf("update with %s = %v, want ErrInvalidForgePRRequest", name, err)
			}
		}
		if _, err := f.UpdatePullRequest(t.Context(), h.Repo, PRClosed, domain.ForgePRUpdate{Base: &base}); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
			t.Errorf("new base of a closed PR = %v, want ErrInvalidForgePRRequest", err)
		}
		if _, err := f.UpdatePullRequest(t.Context(), h.Repo, 999, domain.ForgePRUpdate{Title: &title}); !errors.Is(err, domain.ErrForgeNotFound) {
			t.Errorf("update of unknown PR = %v, want ErrForgeNotFound", err)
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
