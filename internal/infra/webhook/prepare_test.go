package webhook

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// Every event of the core becomes the message that webhooks subscribe to.
func TestPrepare(t *testing.T) {
	ctx, s, w := newHook(t, "https://example.com", domain.WebhookFormatLegacy)
	by, err := s.UpsertIdentity(ctx, "u-1", "dev", "Dev", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddCollabByIdentityAndRepo(ctx, by.ID, "combine", domain.ReadWriteAccess); err != nil {
		t.Fatal(err)
	}
	repo := &domain.Repo{ID: w.RepoID, Name: "combine"}
	issue, pr := &domain.Issue{Number: 1}, &domain.PullRequest{Number: 2}
	const zero, sha = "0000000000000000000000000000000000000000", "1111111111111111111111111111111111111111"
	h := Webhooks{Store: s, Repos: git.NewRepositories(t.TempDir())}
	for _, c := range []struct {
		event domain.RepoEvent
		want  domain.WebhookEventType
	}{
		{domain.RefChanged{Ref: "refs/heads/x", Before: zero, After: sha}, domain.WebhookEventBranchTagCreate},
		{domain.RefChanged{Ref: "refs/heads/x", Before: sha, After: zero}, domain.WebhookEventBranchTagDelete},
		{domain.CollaboratorAdded{IdentityID: by.ID}, domain.WebhookEventCollaborator},
		{domain.CollaboratorRemoved{IdentityID: by.ID}, domain.WebhookEventCollaborator},
		{domain.RepoDeleted{}, domain.WebhookEventRepository},
		{domain.RepoRenamed{}, domain.WebhookEventRepository},
		{domain.RepoVisibilityChanged{}, domain.WebhookEventRepositoryVisibilityChange},
		{domain.IssueOpened{Issue: issue}, domain.WebhookEventIssueOpened},
		{domain.IssueStatusChanged{Issue: issue}, domain.WebhookEventIssueStatusChanged},
		{domain.IssueClosed{Issue: issue}, domain.WebhookEventIssueClosed},
		{domain.IssueCommented{Issue: issue, Comment: &domain.IssueComment{}}, domain.WebhookEventIssueComment},
		{domain.PullRequestOpened{PullRequest: pr}, domain.WebhookEventPullRequestOpened},
		{domain.PullRequestClosed{PullRequest: pr}, domain.WebhookEventPullRequestClosed},
		{domain.PullRequestMerged{PullRequest: pr}, domain.WebhookEventPullRequestMerged},
		{domain.PullRequestReviewed{PullRequest: pr, Review: &domain.PullRequestReview{}}, domain.WebhookEventPullRequestReview},
	} {
		m, err := h.Prepare(ctx, repo, by, c.event)
		if err != nil || m.Event() != c.want || m.RepositoryID() != repo.ID {
			t.Errorf("%T: %+v, %v", c.event, m, err)
		}
	}
	if _, err := h.Prepare(ctx, repo, by, nil); !errors.Is(err, domain.ErrInvalidWebhookEvent) {
		t.Errorf("no event: %v", err)
	}
}
