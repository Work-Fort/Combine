package domain

import (
	"encoding"
	"errors"
)

// WebhookEventType is a kind of webhook event.
type WebhookEventType int

const (
	// WebhookEventBranchTagCreate is a branch or tag create event.
	WebhookEventBranchTagCreate WebhookEventType = 1

	// WebhookEventBranchTagDelete is a branch or tag delete event.
	WebhookEventBranchTagDelete WebhookEventType = 2

	// WebhookEventCollaborator is a collaborator change event.
	WebhookEventCollaborator WebhookEventType = 3

	// WebhookEventPush is a push event.
	WebhookEventPush WebhookEventType = 4

	// WebhookEventRepository is a repository create, delete, rename event.
	WebhookEventRepository WebhookEventType = 5

	// WebhookEventRepositoryVisibilityChange is a repository visibility change event.
	WebhookEventRepositoryVisibilityChange WebhookEventType = 6

	// WebhookEventIssueOpened is an issue opened event.
	WebhookEventIssueOpened WebhookEventType = 7

	// WebhookEventIssueStatusChanged is an issue status changed event.
	WebhookEventIssueStatusChanged WebhookEventType = 8

	// WebhookEventIssueClosed is an issue closed event.
	WebhookEventIssueClosed WebhookEventType = 9

	// WebhookEventIssueComment is an issue comment event.
	WebhookEventIssueComment WebhookEventType = 10

	// WebhookEventPullRequestOpened fires when a pull request is created.
	WebhookEventPullRequestOpened WebhookEventType = 11

	// WebhookEventPullRequestClosed fires when a pull request is closed without merging.
	WebhookEventPullRequestClosed WebhookEventType = 12

	// WebhookEventPullRequestMerged fires when a pull request is merged.
	WebhookEventPullRequestMerged WebhookEventType = 13

	// WebhookEventPullRequestReview fires when a review is submitted.
	WebhookEventPullRequestReview WebhookEventType = 14
)

// WebhookEvents return all events.
func WebhookEvents() []WebhookEventType {
	return []WebhookEventType{
		WebhookEventBranchTagCreate,
		WebhookEventBranchTagDelete,
		WebhookEventCollaborator,
		WebhookEventPush,
		WebhookEventRepository,
		WebhookEventRepositoryVisibilityChange,
		WebhookEventIssueOpened,
		WebhookEventIssueStatusChanged,
		WebhookEventIssueClosed,
		WebhookEventIssueComment,
		WebhookEventPullRequestOpened,
		WebhookEventPullRequestClosed,
		WebhookEventPullRequestMerged,
		WebhookEventPullRequestReview,
	}
}

var webhookEventStrings = map[WebhookEventType]string{
	WebhookEventBranchTagCreate:            "branch_tag_create",
	WebhookEventBranchTagDelete:            "branch_tag_delete",
	WebhookEventCollaborator:               "collaborator",
	WebhookEventPush:                       "push",
	WebhookEventRepository:                 "repository",
	WebhookEventRepositoryVisibilityChange: "repository_visibility_change",
	WebhookEventIssueOpened:                "issue_opened",
	WebhookEventIssueStatusChanged:         "issue_status_changed",
	WebhookEventIssueClosed:                "issue_closed",
	WebhookEventIssueComment:               "issue_comment",
	WebhookEventPullRequestOpened:          "pull_request_opened",
	WebhookEventPullRequestClosed:          "pull_request_closed",
	WebhookEventPullRequestMerged:          "pull_request_merged",
	WebhookEventPullRequestReview:          "pull_request_review",
}

// String returns the string representation of the event.
func (e WebhookEventType) String() string {
	return webhookEventStrings[e]
}

var stringWebhookEvent = map[string]WebhookEventType{
	"branch_tag_create":            WebhookEventBranchTagCreate,
	"branch_tag_delete":            WebhookEventBranchTagDelete,
	"collaborator":                 WebhookEventCollaborator,
	"push":                         WebhookEventPush,
	"repository":                   WebhookEventRepository,
	"repository_visibility_change": WebhookEventRepositoryVisibilityChange,
	"issue_opened":                 WebhookEventIssueOpened,
	"issue_status_changed":         WebhookEventIssueStatusChanged,
	"issue_closed":                 WebhookEventIssueClosed,
	"issue_comment":                WebhookEventIssueComment,
	"pull_request_opened":          WebhookEventPullRequestOpened,
	"pull_request_closed":          WebhookEventPullRequestClosed,
	"pull_request_merged":          WebhookEventPullRequestMerged,
	"pull_request_review":          WebhookEventPullRequestReview,
}

// ErrInvalidWebhookEvent is returned when the event is invalid.
var ErrInvalidWebhookEvent = errors.New("invalid event")

// ParseWebhookEvent parses an event string and returns the event.
func ParseWebhookEvent(s string) (WebhookEventType, error) {
	e, ok := stringWebhookEvent[s]
	if !ok {
		return -1, ErrInvalidWebhookEvent
	}

	return e, nil
}

var (
	_ encoding.TextMarshaler   = WebhookEventType(0)
	_ encoding.TextUnmarshaler = (*WebhookEventType)(nil)
)

// UnmarshalText implements encoding.TextUnmarshaler.
func (e *WebhookEventType) UnmarshalText(text []byte) error {
	ev, err := ParseWebhookEvent(string(text))
	if err != nil {
		return err
	}

	*e = ev
	return nil
}

// MarshalText implements encoding.TextMarshaler.
func (e WebhookEventType) MarshalText() (text []byte, err error) {
	ev := e.String()
	if ev == "" {
		return nil, ErrInvalidWebhookEvent
	}

	return []byte(ev), nil
}
