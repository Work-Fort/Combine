package backend

import (
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

func newIssueEnv(t *testing.T) *prEnv {
	t.Helper()
	e := newPREnv(t, nil)
	for _, issue := range forgetest.FixtureIssues(prRef) {
		e.f.PutIssue(prRef, issue)
	}
	return e
}

func TestForgeIssueRead(t *testing.T) {
	e := newIssueEnv(t)
	ctx := t.Context()
	list, err := e.be.ListForgeIssues(ctx, "org/app", ForgeIssueListInput{State: " Closed", Limit: 1})
	if err != nil || list.Repo != "org/app" || list.Upstream != "github.com/acme/app" || len(list.Issues) != 1 || list.NextCursor == "" {
		t.Fatalf("ListForgeIssues = %+v, %v", list, err)
	}
	if list, err = e.be.ListForgeIssues(ctx, "org/app", ForgeIssueListInput{}); err != nil || len(list.Issues) != 2 {
		t.Errorf("default list = %+v, %v", list, err)
	}
	for _, in := range []ForgeIssueListInput{{State: "merged"}, {Limit: -1}, {Limit: 101}, {Cursor: "bogus"}} {
		if _, err := e.be.ListForgeIssues(ctx, "org/app", in); !errors.Is(err, domain.ErrInvalidForgeIssueRequest) {
			t.Errorf("list %+v = %v, want invalid", in, err)
		}
	}
	if issue, err := e.be.GetForgeIssue(ctx, "org/app", forgetest.IssueOpen); err != nil || len(issue.Comments) != 2 {
		t.Errorf("GetForgeIssue = %+v, %v", issue, err)
	}
	if _, err := e.be.GetForgeIssue(ctx, "org/app", 0); !errors.Is(err, domain.ErrInvalidForgeIssueRequest) {
		t.Errorf("issue 0 = %v", err)
	}
	if _, err := e.be.GetForgeIssue(ctx, "org/nope", 1); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("unknown repo = %v", err)
	}
}

func TestForgeIssueWrites(t *testing.T) {
	e := newIssueEnv(t)
	ctx := t.Context()
	if _, err := e.be.CommentForgeIssue(ctx, "org/app", forgetest.IssueOpen, " \n", bot); !errors.Is(err, domain.ErrInvalidForgeIssueRequest) {
		t.Errorf("empty comment = %v", err)
	}
	if _, err := e.be.CloseForgeIssue(ctx, "org/app", forgetest.IssueOpen, ForgeIssueCloseInput{Reason: "duplicate"}, bot); !errors.Is(err, domain.ErrInvalidForgeIssueRequest) {
		t.Errorf("unknown reason = %v", err)
	}
	if got := e.f.Issue(prRef, forgetest.IssueOpen); got.State != "open" || len(got.Comments) != 2 || strings.Contains(e.logs.String(), "forge_issue_") {
		t.Fatalf("refused writes reached the forge: %+v", got)
	}

	for _, tc := range []struct {
		action string
		write  func() error
		want   []string
	}{
		{"comment", func() error {
			_, err := e.be.CommentForgeIssue(ctx, "org/app", forgetest.IssueOpen, "private words", bot)
			return err
		}, nil},
		{"close", func() error {
			i, err := e.be.CloseForgeIssue(ctx, "org/app", forgetest.IssueOpen, ForgeIssueCloseInput{Comment: "private words", Reason: "Not-Planned"}, bot)
			if err == nil && (i.State != "closed" || i.StateReason != "not_planned" || i.CommentsCount != 4) {
				t.Errorf("closed issue = %+v", i)
			}
			return err
		}, []string{"reason=not_planned", "commented=true"}},
		{"reopen", func() error {
			i, err := e.be.ReopenForgeIssue(ctx, "org/app", forgetest.IssueOpen, "", bot)
			if err == nil && i.State != "open" {
				t.Errorf("reopened issue = %+v", i)
			}
			return err
		}, []string{"commented=false"}},
	} {
		for _, denied := range []bool{false, true} {
			e.f.DenyIssues(prRef, false, denied)
			e.logs.Reset()
			if err := tc.write(); errors.Is(err, domain.ErrForgeAccessDenied) != denied || !denied && err != nil {
				t.Errorf("%s (denied %t) = %v", tc.action, denied, err)
			}
			text := e.logs.String()
			for _, want := range append(tc.want, "audit=forge_issue_"+tc.action, "actor_id=u-1", "actor_name=flow-bot", "on_behalf_of=combine-lead",
				"repo=org/app", "upstream=github.com/acme/app", "issue_number=11") {
				if !strings.Contains(text, want) {
					t.Errorf("%s (denied %t) log lacks %s: %s", tc.action, denied, want, text)
				}
			}
			if strings.Contains(text, "private words") || strings.Contains(text, "failed") != denied {
				t.Errorf("%s (denied %t) log = %s", tc.action, denied, text)
			}
		}
	}
}
