package forgetest

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Numbers of the fixture issues. IssuePR is a pull request, which shares the
// numbers of the issues.
const (
	IssueOpen       = 11 // open, with two comments
	IssueNotPlanned = 12 // closed as not planned
	IssuePR         = 13
	IssueBare       = 14 // open, without body, labels, assignees and comments
	IssueCompleted  = 15 // closed as completed
)

// FixtureIssues are the issues every issue harness arranges on Repo.
func FixtureIssues(repo domain.ForgeRepoRef) []domain.ForgeIssue {
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	closed := at.Add(time.Hour)
	issue := func(n int, title, state, reason string) domain.ForgeIssue {
		i := domain.ForgeIssue{
			Number: n, Title: title, State: state, StateReason: reason, Author: "octocat", CreatedAt: at, UpdatedAt: at,
			URL: "https://" + repo.Host + "/" + repo.Owner + "/" + repo.Name + "/issues/" + strconv.Itoa(n),
		}
		if state == domain.ForgeIssueStateClosed {
			i.ClosedAt = &closed
		}
		return i
	}
	open := issue(IssueOpen, "Crash at start", domain.ForgeIssueStateOpen, "")
	open.Body, open.Labels, open.Assignees = "It crashes.", []string{"bug", "p1"}, []string{"hubot"}
	for i, body := range []string{"Same here", "Fixed in main?"} {
		id := int64(101 + i)
		open.Comments = append(open.Comments, domain.ForgeIssueComment{
			ID: id, Author: "hubot", Body: body, CreatedAt: at, UpdatedAt: at, URL: open.URL + "#issuecomment-" + strconv.FormatInt(id, 10),
		})
	}
	open.CommentsCount = len(open.Comments)
	return []domain.ForgeIssue{
		open,
		issue(IssueNotPlanned, "Rewrite it", domain.ForgeIssueStateClosed, domain.ForgeIssueNotPlanned),
		issue(IssueBare, "Bare", domain.ForgeIssueStateOpen, ""),
		issue(IssueCompleted, "Done", domain.ForgeIssueStateClosed, domain.ForgeIssueCompleted),
	}
}

// IssueHarness gives the issue suite forges whose repository Repo holds
// FixtureIssues and an open pull request with the number IssuePR.
type IssueHarness struct {
	// New returns a forge in the fixture state.
	New func(t *testing.T) domain.ForgeIssues
	// ReadOnly returns a forge whose token may read issues but not write.
	ReadOnly func(t *testing.T) domain.ForgeIssues
	// Repo holds the fixture; Missing does not exist.
	Repo, Missing domain.ForgeRepoRef
}

// RunIssues is the conformance suite of domain.ForgeIssues adapters.
func RunIssues(t *testing.T, h IssueHarness) {
	get := func(t *testing.T, f domain.ForgeIssues, number int) *domain.ForgeIssue {
		t.Helper()
		issue, err := f.GetIssue(t.Context(), h.Repo, number)
		if err != nil {
			t.Fatal(err)
		}
		return issue
	}

	t.Run("Get", func(t *testing.T) {
		f := h.New(t)
		for _, want := range FixtureIssues(h.Repo) {
			if got := get(t, f, want.Number); asJSON(t, got) != asJSON(t, want) {
				t.Errorf("issue =\n%s\nwant\n%s", asJSON(t, got), asJSON(t, want))
			}
		}
		for _, number := range []int{999, IssuePR} {
			if _, err := f.GetIssue(t.Context(), h.Repo, number); !errors.Is(err, domain.ErrForgeIssueNotFound) {
				t.Errorf("issue %d = %v, want ErrForgeIssueNotFound", number, err)
			}
		}
		if _, err := f.GetIssue(t.Context(), h.Missing, IssueOpen); err == nil {
			t.Error("issue of a missing repo succeeded")
		}
	})

	t.Run("List", func(t *testing.T) {
		f := h.New(t)
		for state, want := range map[string][]int{
			"":                           {IssueBare, IssueOpen},
			domain.ForgeIssueStateOpen:   {IssueBare, IssueOpen},
			domain.ForgeIssueStateClosed: {IssueCompleted, IssueNotPlanned},
			domain.ForgeIssueStateAll:    {IssueCompleted, IssueBare, IssueNotPlanned, IssueOpen},
		} {
			for _, limit := range []int{1, 2, 3, 100} {
				var got []int
				opts := domain.ForgeIssueListOptions{State: state, Limit: limit}
				for calls := 0; ; calls++ {
					page, err := f.ListIssues(t.Context(), h.Repo, opts)
					if err != nil {
						t.Fatal(err)
					}
					if len(page.Issues) > limit || calls > 10 {
						t.Fatalf("list %q limit %d: %d issues on page %d", state, limit, len(page.Issues), calls)
					}
					for _, i := range page.Issues {
						got = append(got, i.Number)
						if i.Comments != nil || i.Number == IssueOpen && i.CommentsCount != 2 {
							t.Errorf("listed issue = %s, want the comment count only", asJSON(t, i))
						}
					}
					if opts.Cursor = page.NextCursor; opts.Cursor == "" {
						break
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("list %q limit %d = %v, want %v", state, limit, got, want)
				}
			}
		}
		if _, err := f.ListIssues(t.Context(), h.Repo, domain.ForgeIssueListOptions{Limit: 1, Cursor: "bogus"}); !errors.Is(err, domain.ErrInvalidForgeIssueRequest) {
			t.Errorf("bogus cursor = %v, want ErrInvalidForgeIssueRequest", err)
		}
		if _, err := f.ListIssues(t.Context(), h.Missing, domain.ForgeIssueListOptions{Limit: 1}); !errors.Is(err, domain.ErrForgeRepoNotFound) {
			t.Errorf("list of a missing repo = %v, want ErrForgeRepoNotFound", err)
		}
	})

	t.Run("Comment", func(t *testing.T) {
		f := h.New(t)
		c, err := f.CommentIssue(t.Context(), h.Repo, IssueOpen, "On it")
		if err != nil {
			t.Fatal(err)
		}
		if c.ID == 0 || c.Body != "On it" || c.Author == "" || c.URL == "" || c.CreatedAt.IsZero() {
			t.Errorf("comment = %s", asJSON(t, c))
		}
		if got := get(t, f, IssueOpen); got.CommentsCount != 3 || len(got.Comments) != 3 || got.Comments[2].ID != c.ID {
			t.Errorf("issue after comment = %s", asJSON(t, got))
		}
	})

	t.Run("Close", func(t *testing.T) {
		f := h.New(t)
		for _, step := range []struct {
			number, comments int
			req              domain.ForgeIssueCloseRequest
			reason           string
		}{
			{IssueOpen, 3, domain.ForgeIssueCloseRequest{Comment: "Won't do", Reason: domain.ForgeIssueNotPlanned}, domain.ForgeIssueNotPlanned},
			{IssueBare, 0, domain.ForgeIssueCloseRequest{}, domain.ForgeIssueCompleted},
			// Closing again keeps the reason, unless there is a new one.
			{IssueNotPlanned, 0, domain.ForgeIssueCloseRequest{}, domain.ForgeIssueNotPlanned},
			{IssueNotPlanned, 1, domain.ForgeIssueCloseRequest{Comment: "Still no"}, domain.ForgeIssueNotPlanned},
			{IssueNotPlanned, 1, domain.ForgeIssueCloseRequest{Reason: domain.ForgeIssueCompleted}, domain.ForgeIssueCompleted},
		} {
			got, err := f.CloseIssue(t.Context(), h.Repo, step.number, step.req)
			if err != nil {
				t.Fatal(err)
			}
			for _, i := range []*domain.ForgeIssue{got, get(t, f, step.number)} {
				if i.Number != step.number || i.State != domain.ForgeIssueStateClosed || i.StateReason != step.reason || i.ClosedAt == nil || i.CommentsCount != step.comments {
					t.Errorf("close %d %+v = %s", step.number, step.req, asJSON(t, i))
				}
			}
		}
	})

	t.Run("Reopen", func(t *testing.T) {
		f := h.New(t)
		for _, number := range []int{IssueCompleted, IssueBare} {
			got, err := f.ReopenIssue(t.Context(), h.Repo, number, domain.ForgeIssueReopenRequest{Comment: "Not fixed"})
			if err != nil {
				t.Fatal(err)
			}
			for _, i := range []*domain.ForgeIssue{got, get(t, f, number)} {
				if i.Number != number || i.State != domain.ForgeIssueStateOpen || i.ClosedAt != nil || i.CommentsCount != 1 {
					t.Errorf("reopen %d = %s", number, asJSON(t, i))
				}
			}
		}
	})

	writes := func(f domain.ForgeIssues, number int) map[string]error {
		_, comment := f.CommentIssue(t.Context(), h.Repo, number, "x")
		_, closing := f.CloseIssue(t.Context(), h.Repo, number, domain.ForgeIssueCloseRequest{Comment: "x"})
		_, reopen := f.ReopenIssue(t.Context(), h.Repo, number, domain.ForgeIssueReopenRequest{Comment: "x"})
		return map[string]error{"comment": comment, "close": closing, "reopen": reopen}
	}

	t.Run("WriteUnknown", func(t *testing.T) {
		for _, number := range []int{999, IssuePR} {
			for name, err := range writes(h.New(t), number) {
				if !errors.Is(err, domain.ErrForgeIssueNotFound) {
					t.Errorf("%s of %d = %v, want ErrForgeIssueNotFound", name, number, err)
				}
			}
		}
	})

	t.Run("ReadOnlyToken", func(t *testing.T) {
		f := h.ReadOnly(t)
		get(t, f, IssueOpen)
		for name, err := range writes(f, IssueOpen) {
			var perm *domain.ForgePermissionError
			if !errors.As(err, &perm) || perm.Permission != "issues:write" || !errors.Is(err, domain.ErrForgeAccessDenied) {
				t.Errorf("%s without issues:write = %v", name, err)
			}
		}
	})
}
