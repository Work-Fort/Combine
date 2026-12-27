package webhook

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
)

// MarshalStandardWebhook encodes payload as its Standard Webhooks body, with
// the matching workfort.combine.v1 message as data and at as the event time.
// It returns an error for events the contract doesn't cover. Bytes that aren't
// valid UTF-8 are replaced, as encoding/json does for the legacy payload.
func MarshalStandardWebhook(payload domain.WebhookMessage, at time.Time) ([]byte, error) {
	typ, msg, err := eventToProto(payload)
	if err != nil {
		return nil, err
	}
	replaceInvalidUTF8(msg.ProtoReflect())
	return wire.MarshalStandardWebhook(typ, at, msg)
}

// validUTF8 replaces every byte of s that isn't valid UTF-8 with U+FFFD. Unlike
// strings.ToValidUTF8 it doesn't merge adjacent ones, to match encoding/json.
func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string([]rune(s))
}

// replaceInvalidUTF8 applies validUTF8 to every string in m, because Proto
// refuses to encode anything else. The contract has no map fields.
func replaceInvalidUTF8(m protoreflect.Message) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		isString := fd.Kind() == protoreflect.StringKind
		isMessage := fd.Kind() == protoreflect.MessageKind
		switch {
		case fd.IsMap():
		case fd.IsList():
			list := v.List()
			for i := range list.Len() {
				if isString {
					list.Set(i, protoreflect.ValueOfString(validUTF8(list.Get(i).String())))
				} else if isMessage {
					replaceInvalidUTF8(list.Get(i).Message())
				}
			}
		case isString:
			m.Set(fd, protoreflect.ValueOfString(validUTF8(v.String())))
		case isMessage:
			replaceInvalidUTF8(v.Message())
		}
		return true
	})
}

// eventToProto converts a legacy payload to its Standard Webhooks type and
// workfort.combine.v1 message.
func eventToProto(payload domain.WebhookMessage) (string, proto.Message, error) {
	var (
		msg    proto.Message
		action string // only for events whose type depends on the action
	)
	switch e := payload.(type) {
	case PushEvent:
		msg = pushToProto(e)
	case BranchTagEvent:
		msg = refChangedToProto(e)
	case PullRequestOpenedEvent:
		msg = pullRequestEventToProto(e.Common, e.Sender, e.PullRequest, "opened")
	case PullRequestClosedEvent:
		msg = pullRequestEventToProto(e.Common, e.Sender, e.PullRequest, "closed")
	case PullRequestMergedEvent:
		msg = pullRequestEventToProto(e.Common, e.Sender, e.PullRequest, "merged")
	case PullRequestReviewEvent:
		msg = reviewEventToProto(e)
	case IssueOpenedEvent:
		msg = issueEventToProto(e.Common, e.Sender, e.Issue, "opened")
	case IssueStatusChangedEvent:
		p := issueEventToProto(e.Common, e.Sender, e.Issue, "status_changed")
		p.OldStatus = e.OldStatus
		p.NewStatus = e.NewStatus
		msg = p
	case IssueClosedEvent:
		p := issueEventToProto(e.Common, e.Sender, e.Issue, "closed")
		p.Resolution = e.Resolution
		msg = p
	case IssueCommentEvent:
		p := issueEventToProto(e.Common, e.Sender, e.Issue, "commented")
		p.Comment = &combinev1.CommentInfo{
			Id:        idString(e.Comment.ID),
			Body:      e.Comment.Body,
			Author:    userToProto(e.Comment.Author),
			CreatedAt: ts(e.Comment.CreatedAt),
		}
		msg = p
	case RepositoryEvent:
		p, err := repositoryEventToProto(e)
		if err != nil {
			return "", nil, err
		}
		action, msg = p.Action, p
	case CollaboratorEvent:
		p, err := collaboratorEventToProto(e)
		if err != nil {
			return "", nil, err
		}
		action, msg = p.Action, p
	default:
		return "", nil, fmt.Errorf("%w: no Standard Webhooks payload for %T", domain.ErrInvalidWebhookEvent, payload)
	}

	typ, err := standardWebhookType(payload.Event(), action)
	if err != nil {
		return "", nil, err
	}
	return typ, msg, nil
}

// standardWebhookType maps a legacy event (and, where the legacy event is
// shared by several actions, its action) to the Standard Webhooks type.
func standardWebhookType(ev domain.WebhookEventType, action string) (string, error) {
	switch ev {
	case domain.WebhookEventPush:
		return "repo.pushed", nil
	case domain.WebhookEventBranchTagCreate:
		return "repo.ref.created", nil
	case domain.WebhookEventBranchTagDelete:
		return "repo.ref.deleted", nil
	case domain.WebhookEventCollaborator:
		return "repo.collaborator." + action, nil
	case domain.WebhookEventRepository, domain.WebhookEventRepositoryVisibilityChange:
		return "repo." + action, nil
	case domain.WebhookEventIssueOpened:
		return "issue.opened", nil
	case domain.WebhookEventIssueStatusChanged:
		return "issue.status_changed", nil
	case domain.WebhookEventIssueClosed:
		return "issue.closed", nil
	case domain.WebhookEventIssueComment:
		return "issue.commented", nil
	case domain.WebhookEventPullRequestOpened:
		return "pull_request.opened", nil
	case domain.WebhookEventPullRequestClosed:
		return "pull_request.closed", nil
	case domain.WebhookEventPullRequestMerged:
		return "pull_request.merged", nil
	case domain.WebhookEventPullRequestReview:
		return "pull_request.review.submitted", nil
	}
	return "", fmt.Errorf("%w: no Standard Webhooks type for event %d", domain.ErrInvalidWebhookEvent, int(ev))
}

// ts returns nil for a time that isn't set or that Proto can't encode, such as
// a commit date after the year 9999.
func ts(tm time.Time) *timestamppb.Timestamp {
	p := timestamppb.New(tm)
	if tm.IsZero() || !p.IsValid() {
		return nil
	}
	return p
}

func tsPtr(tm *time.Time) *timestamppb.Timestamp {
	if tm == nil {
		return nil
	}
	return ts(*tm)
}

func idString(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func userToProto(u User) *commonv1.ActorRef {
	if u == (User{}) {
		return nil
	}
	return &commonv1.ActorRef{Id: idString(u.ID), Username: u.Username}
}

func userPtrToProto(u *User) *commonv1.ActorRef {
	if u == nil {
		return nil
	}
	return userToProto(*u)
}

func identitySenderToProto(s IdentitySender) *commonv1.ActorRef {
	if s == (IdentitySender{}) {
		return nil
	}
	return &commonv1.ActorRef{Id: s.ID, Username: s.Username}
}

func repositoryToProto(r Repository) *combinev1.RepositoryInfo {
	return &combinev1.RepositoryInfo{
		Id:            idString(r.ID),
		Name:          r.Name,
		ProjectName:   r.ProjectName,
		Description:   r.Description,
		DefaultBranch: r.DefaultBranch,
		Private:       r.Private,
		Owner:         userToProto(r.Owner),
		HttpUrl:       r.HTTPURL,
		SshUrl:        r.SSHURL,
		CreatedAt:     ts(r.CreatedAt),
		UpdatedAt:     ts(r.UpdatedAt),
	}
}

func authorToProto(a Author) *combinev1.CommitAuthor {
	return &combinev1.CommitAuthor{Name: a.Name, Email: a.Email, Date: ts(a.Date)}
}

func meta(subject string) *commonv1.EventMeta {
	return &commonv1.EventMeta{Source: "combine", Subject: subject}
}

func pushToProto(e PushEvent) *combinev1.RepoPushed {
	p := &combinev1.RepoPushed{
		Meta:       meta(e.Repository.Name),
		Repository: repositoryToProto(e.Repository),
		Sender:     userToProto(e.Sender),
		Ref:        e.Ref,
		BeforeSha:  e.Before,
		AfterSha:   e.After,
	}
	for _, c := range e.Commits {
		p.Commits = append(p.Commits, &combinev1.CommitInfo{
			Sha:       c.ID,
			Title:     c.Title,
			Message:   c.Message,
			Author:    authorToProto(c.Author),
			Committer: authorToProto(c.Committer),
			Timestamp: ts(c.Timestamp),
		})
	}
	return p
}

func refChangedToProto(e BranchTagEvent) *combinev1.RefChanged {
	action := "created"
	if e.Deleted {
		action = "deleted"
	}
	refType := "branch"
	if strings.HasPrefix(e.Ref, "refs/tags/") {
		refType = "tag"
	}
	return &combinev1.RefChanged{
		Meta:       meta(e.Repository.Name),
		Action:     action,
		RefType:    refType,
		Repository: repositoryToProto(e.Repository),
		Sender:     userToProto(e.Sender),
		Ref:        e.Ref,
		BeforeSha:  e.Before,
		AfterSha:   e.After,
	}
}

func pullRequestInfoToProto(p PullRequestPayload) *combinev1.PullRequestInfo {
	return &combinev1.PullRequestInfo{
		Number:       uint32(p.Number),
		Title:        p.Title,
		Body:         p.Body,
		SourceBranch: p.SourceBranch,
		TargetBranch: p.TargetBranch,
		Status:       p.Status,
		MergeMethod:  p.MergeMethod,
		Author:       userToProto(p.Author),
		MergedBy:     userPtrToProto(p.MergedBy),
		Assignee:     userPtrToProto(p.Assignee),
		CreatedAt:    ts(p.CreatedAt),
		UpdatedAt:    ts(p.UpdatedAt),
		MergedAt:     tsPtr(p.MergedAt),
		ClosedAt:     tsPtr(p.ClosedAt),
	}
}

func pullRequestEventToProto(c Common, sender IdentitySender, pr PullRequestPayload, action string) *combinev1.PullRequestEvent {
	return &combinev1.PullRequestEvent{
		Meta:        meta(c.Repository.Name),
		Action:      action,
		Repository:  repositoryToProto(c.Repository),
		Sender:      identitySenderToProto(sender),
		PullRequest: pullRequestInfoToProto(pr),
	}
}

func reviewEventToProto(e PullRequestReviewEvent) *combinev1.PullRequestReviewEvent {
	return &combinev1.PullRequestReviewEvent{
		Meta:        meta(e.Repository.Name),
		Action:      "submitted",
		Repository:  repositoryToProto(e.Repository),
		Sender:      identitySenderToProto(e.Sender),
		PullRequest: pullRequestInfoToProto(e.PullRequest),
		Review: &combinev1.ReviewInfo{
			Id:            idString(e.Review.ID),
			Author:        userToProto(e.Review.Author),
			State:         e.Review.State,
			Body:          e.Review.Body,
			CommentsCount: uint32(e.Review.Comments),
		},
	}
}

func issueInfoToProto(p IssuePayload) *combinev1.IssueInfo {
	return &combinev1.IssueInfo{
		Number:     uint32(p.Number),
		Title:      p.Title,
		Body:       p.Body,
		Status:     p.Status,
		Resolution: p.Resolution,
		Author:     userToProto(p.Author),
		Assignee:   userPtrToProto(p.Assignee),
		Labels:     p.Labels,
		CreatedAt:  ts(p.CreatedAt),
		UpdatedAt:  ts(p.UpdatedAt),
		ClosedAt:   tsPtr(p.ClosedAt),
	}
}

func issueEventToProto(c Common, sender IdentitySender, issue IssuePayload, action string) *combinev1.IssueEvent {
	return &combinev1.IssueEvent{
		Meta:       meta(c.Repository.Name),
		Action:     action,
		Repository: repositoryToProto(c.Repository),
		Sender:     identitySenderToProto(sender),
		Issue:      issueInfoToProto(issue),
	}
}

// repositoryActions maps legacy RepositoryEvent actions to the contract's
// past-tense actions.
var repositoryActions = map[RepositoryEventAction]string{
	RepositoryEventActionDelete:              "deleted",
	RepositoryEventActionRename:              "renamed",
	RepositoryEventActionVisibilityChange:    "visibility_changed",
	RepositoryEventActionDefaultBranchChange: "default_branch_changed",
}

func repositoryEventToProto(e RepositoryEvent) (*combinev1.RepositoryEvent, error) {
	action, ok := repositoryActions[e.Action]
	if !ok {
		return nil, fmt.Errorf("unmapped repository action %q", e.Action)
	}
	return &combinev1.RepositoryEvent{
		Meta:       meta(e.Repository.Name),
		Action:     action,
		Repository: repositoryToProto(e.Repository),
		Sender:     userToProto(e.Sender),
	}, nil
}

// accessLevels maps Combine access levels to the contract's open access-level
// vocabulary.
var accessLevels = map[domain.AccessLevel]string{
	domain.NoAccess:        "none",
	domain.ReadOnlyAccess:  "read",
	domain.ReadWriteAccess: "write",
	domain.AdminAccess:     "admin",
}

func collaboratorEventToProto(e CollaboratorEvent) (*combinev1.CollaboratorEvent, error) {
	switch e.Action {
	case CollaboratorEventAdded, CollaboratorEventRemoved:
	default:
		return nil, fmt.Errorf("unmapped collaborator action %q", e.Action)
	}
	level, ok := accessLevels[e.AccessLevel]
	if !ok {
		return nil, fmt.Errorf("unmapped access level %d", int(e.AccessLevel))
	}
	return &combinev1.CollaboratorEvent{
		Meta:         meta(e.Repository.Name),
		Action:       string(e.Action),
		Repository:   repositoryToProto(e.Repository),
		Sender:       userToProto(e.Sender),
		Collaborator: userToProto(e.Collaborator),
		AccessLevel:  level,
	}, nil
}
