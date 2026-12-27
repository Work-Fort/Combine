package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Contributions checks domain.ContributionStore, and the IDs in upstream events.
func Contributions(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	repo := &domain.Repo{Name: uuid.NewString()}
	if err := s.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	repo, err := s.GetRepoByName(ctx, repo.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetContribution(ctx, repo.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no contribution: %v", err)
	}
	c := &domain.RepoContribution{
		RepoID: repo.ID, Provider: "github", UpstreamRepoID: "gh-1", ForkRepoID: "gh-2", UpstreamBaseRef: "trunk", UpstreamName: "acme/orbit", ForkName: "one/orbit",
		UpstreamVisibility: domain.ForgePublic, ForkVisibility: domain.ForgePrivate, ForkVerified: true, AccountID: "acct-1", AccountLogin: "one", Revision: 1,
	}
	for range 2 {
		if err := s.SaveContribution(ctx, c); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetContribution(ctx, repo.ID); err != nil || !reflect.DeepEqual(got, c) {
			t.Errorf("contribution = %+v, %v, want %+v", got, err, c)
		}
		c.UpstreamName, c.ForkName, c.UpstreamVisibility, c.ForkVisibility = "acme/comet", "two/orbit", domain.ForgePrivate, domain.ForgePublic
		c.ForkVerified, c.AccountID, c.AccountLogin, c.Revision = false, "acct-2", "two", 2
	}
	same := *c
	same.ForkRepoID = same.UpstreamRepoID
	if err := s.SaveContribution(ctx, &same); err == nil {
		t.Error("a repository is a fork of itself")
	}

	at := time.UnixMilli(1_800_000_000_123)
	pr := func(number int64, checked time.Time) *domain.ContributionPR {
		p := &domain.ContributionPR{RepoID: repo.ID, Number: number, HeadBranch: "wi-1", HeadSHA: "a", BaseRef: "trunk", Open: true, CheckedAt: checked}
		if err := s.TrackContributionPR(ctx, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first, second := pr(7, at), pr(8, time.Time{})
	list := func(want ...*domain.ContributionPR) {
		t.Helper()
		got, err := s.ListContributionPRs(ctx, repo.ID)
		if err != nil || len(got) != len(want) {
			t.Fatalf("pull requests = %v, %v, want %d", got, err, len(want))
		}
		for i := range got {
			g, w := *got[i], *want[i]
			if !g.CheckedAt.Equal(w.CheckedAt) || g.CheckedAt.IsZero() != w.CheckedAt.IsZero() {
				t.Errorf("#%d checked at %s, want %s", g.Number, g.CheckedAt, w.CheckedAt)
			}
			if g.CheckedAt = w.CheckedAt; g != w {
				t.Errorf("pull request = %+v, want %+v", g, w)
			}
		}
	}
	list(second, first)
	second.HeadSHA, second.CheckedAt, second.Validator = "b", at.Add(time.Hour), domain.ForgeValidator{ETag: "e", Request: "r"}
	if err := s.SaveContributionPR(ctx, second); err != nil {
		t.Fatal(err)
	}
	list(first, second)
	pr(8, time.Time{}) // known already
	list(first, second)
	first.Open = false
	if err := s.SaveContributionPR(ctx, first); err != nil {
		t.Fatal(err)
	}
	list(second)

	feed, err := s.EnsureUpstreamFeed(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	e := &domain.UpstreamEvent{ID: uuid.NewString(), UpstreamRepo: "acme/comet", Type: "pull_request", Action: "closed", OccurredAt: at, RecordedAt: at, UpstreamRepoID: "gh-1", HeadRepoID: "gh-2", MergeSHA: "c"}
	if err := s.CommitUpstreamPoll(ctx, &domain.UpstreamPollCommit{Feed: feed, State: &domain.UpstreamPollState{Source: "github"}, Events: []*domain.UpstreamEvent{e}}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListUpstreamEvents(ctx, repo.ID, 0, 10)
	if err != nil || len(page.Events) != 1 || page.Events[0].UpstreamRepoID != "gh-1" || page.Events[0].HeadRepoID != "gh-2" || page.Events[0].MergeSHA != "c" {
		t.Errorf("events = %+v, %v", page, err)
	}

	if err := s.DeleteRepoByName(ctx, repo.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetContribution(ctx, repo.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("the contribution of a deleted repository: %v", err)
	}
	list()
}
