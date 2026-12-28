package web

import (
	"strconv"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
)

// upstreamEventPageAnswer returns a page of the upstream event feed in its
// Proto type.
func upstreamEventPageAnswer(p *domain.UpstreamEventPage) *combinev1.UpstreamEventPage {
	page := &combinev1.UpstreamEventPage{
		Events:    make([]*combinev1.UpstreamEvent, len(p.Events)),
		FeedId:    p.FeedID,
		NextAfter: p.NextAfter,
		OldestSeq: p.OldestSeq,
		LatestSeq: p.LatestSeq,
		HasMore:   p.HasMore,
	}
	for i, e := range p.Events {
		page.Events[i] = upstreamEventAnswer(e)
	}
	return page
}

func upstreamEventAnswer(e *domain.UpstreamEvent) *combinev1.UpstreamEvent {
	event := &combinev1.UpstreamEvent{
		Id:                e.ID,
		Seq:               e.Seq,
		Source:            e.Source,
		Repo:              e.Repo,
		UpstreamRepo:      e.UpstreamRepo,
		Type:              e.Type,
		Action:            e.Action,
		Result:            e.Result,
		Backfill:          e.Backfill,
		Actor:             e.Actor,
		AuthorAssociation: e.AuthorAssociation,
		Url:               e.URL,
		Title:             e.Title,
		CommitSha:         e.CommitSHA,
		Branch:            e.Branch,
		HeadRepo:          e.HeadRepo,
		TargetBranch:      e.TargetBranch,
		Number:            uint32(e.Number),
		RunAttempt:        uint32(e.RunAttempt),
		Tag:               e.Tag,
		UpstreamRepoId:    e.UpstreamRepoID,
		HeadRepoId:        e.HeadRepoID,
		MergeSha:          e.MergeSHA,
	}
	if e.RunID != 0 {
		event.RunId = strconv.FormatInt(e.RunID, 10)
	}
	if !e.OccurredAt.IsZero() {
		event.OccurredAt = timestamppb.New(e.OccurredAt)
	}
	if !e.RecordedAt.IsZero() {
		event.RecordedAt = timestamppb.New(e.RecordedAt)
	}
	return event
}
