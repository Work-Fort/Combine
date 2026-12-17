package webhook

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Contract tests between Combine's native repository webhook payloads and the
// workfort.combine.v1 Standard Webhooks payloads (github.com/Work-Fort/Proto
// v0.2.0). Legacy webhook delivery is unchanged; these tests pin how every
// legacy field maps onto the contract so delivery can later switch to
// wire.MarshalStandardWebhook without losing data.

// standardWebhookType maps a legacy event (and, where the legacy event is
// shared by several actions, its action) to the Standard Webhooks type.
func standardWebhookType(t *testing.T, ev Event, action string) string {
	t.Helper()
	switch ev {
	case EventPush:
		return "repo.pushed"
	case EventBranchTagCreate:
		return "repo.ref.created"
	case EventBranchTagDelete:
		return "repo.ref.deleted"
	case EventCollaborator:
		return "repo.collaborator." + action
	case EventRepository, EventRepositoryVisibilityChange:
		return "repo." + action
	case EventIssueOpened:
		return "issue.opened"
	case EventIssueStatusChanged:
		return "issue.status_changed"
	case EventIssueClosed:
		return "issue.closed"
	case EventIssueComment:
		return "issue.commented"
	case EventPullRequestOpened:
		return "pull_request.opened"
	case EventPullRequestClosed:
		return "pull_request.closed"
	case EventPullRequestMerged:
		return "pull_request.merged"
	case EventPullRequestReview:
		return "pull_request.review.submitted"
	}
	t.Fatalf("no Standard Webhooks type for legacy event %q", ev)
	return ""
}

func ts(tm time.Time) *timestamppb.Timestamp {
	if tm.IsZero() {
		return nil
	}
	return timestamppb.New(tm)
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

func repositoryEventToProto(t *testing.T, e RepositoryEvent) *combinev1.RepositoryEvent {
	t.Helper()
	action, ok := repositoryActions[e.Action]
	if !ok {
		t.Fatalf("unmapped repository action %q", e.Action)
	}
	return &combinev1.RepositoryEvent{
		Meta:       meta(e.Repository.Name),
		Action:     action,
		Repository: repositoryToProto(e.Repository),
		Sender:     userToProto(e.Sender),
	}
}

// accessLevels maps Combine access levels to the contract's open access-level
// vocabulary.
var accessLevels = map[domain.AccessLevel]string{
	domain.NoAccess:        "none",
	domain.ReadOnlyAccess:  "read",
	domain.ReadWriteAccess: "write",
	domain.AdminAccess:     "admin",
}

func collaboratorEventToProto(t *testing.T, e CollaboratorEvent) *combinev1.CollaboratorEvent {
	t.Helper()
	level, ok := accessLevels[e.AccessLevel]
	if !ok {
		t.Fatalf("unmapped access level %v", e.AccessLevel)
	}
	return &combinev1.CollaboratorEvent{
		Meta:         meta(e.Repository.Name),
		Action:       string(e.Action),
		Repository:   repositoryToProto(e.Repository),
		Sender:       userToProto(e.Sender),
		Collaborator: userToProto(e.Collaborator),
		AccessLevel:  level,
	}
}

// --- fixtures ---------------------------------------------------------------

var (
	fxCreated = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fxUpdated = time.Date(2026, 12, 17, 9, 8, 34, 526820000, time.UTC)
	fxClosed  = fxUpdated.Add(time.Hour)
)

func fxCommon(ev Event) Common {
	return Common{
		EventType: ev,
		Repository: Repository{
			ID:            17,
			Name:          "combine",
			ProjectName:   "Combine",
			Description:   "Git hosting",
			DefaultBranch: "master",
			Private:       true,
			Owner:         User{ID: 3, Username: "owner"},
			HTTPURL:       "https://git.example.com/combine.git",
			SSHURL:        "ssh://git.example.com/combine.git",
			CreatedAt:     fxCreated,
			UpdatedAt:     fxUpdated,
		},
		Sender: User{ID: 4, Username: "pusher"},
	}
}

func fxSender() IdentitySender {
	return IdentitySender{ID: "id_0123", Username: "alice"}
}

func fxPR() PullRequestPayload {
	mm := "squash"
	closed := fxClosed
	return PullRequestPayload{
		Number:       42,
		Title:        "feat: proto",
		Body:         "Adopt Proto",
		SourceBranch: "feat/proto",
		TargetBranch: "master",
		Status:       "merged",
		MergeMethod:  &mm,
		Author:       User{ID: 5, Username: "alice"},
		MergedBy:     &User{ID: 6, Username: "bob"},
		Assignee:     &User{ID: 7, Username: "carol"},
		CreatedAt:    fxCreated,
		UpdatedAt:    fxUpdated,
		MergedAt:     &closed,
		ClosedAt:     &closed,
	}
}

func fxIssue() IssuePayload {
	closed := fxClosed
	return IssuePayload{
		Number:     7,
		Title:      "Bug",
		Body:       "Broken",
		Status:     "closed",
		Resolution: "fixed",
		Author:     User{ID: 5, Username: "alice"},
		Assignee:   &User{ID: 7, Username: "carol"},
		Labels:     []string{"bug", "p1"},
		CreatedAt:  fxCreated,
		UpdatedAt:  fxUpdated,
		ClosedAt:   &closed,
	}
}

type contractCase struct {
	name    string
	legacy  any
	event   Event
	action  string
	payload proto.Message
	newDst  func() proto.Message
	// renames maps legacy JSON key paths to contract key paths. An empty
	// target means the legacy field is carried by the envelope or action.
	renames map[string]string
}

var commonRenames = map[string]string{
	"event": "", // Standard Webhooks envelope `type`
}

func withRenames(extra map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range commonRenames {
		m[k] = v
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func contractCases(t *testing.T) []contractCase {
	t.Helper()
	push := PushEvent{
		Common: fxCommon(EventPush),
		Ref:    "refs/heads/master",
		Before: "1111111111111111111111111111111111111111",
		After:  "2222222222222222222222222222222222222222",
		Commits: []Commit{{
			ID:        "2222222222222222222222222222222222222222",
			Message:   "feat: proto\n\nBody",
			Title:     "feat: proto",
			Author:    Author{Name: "Alice", Email: "alice@example.com", Date: fxCreated},
			Committer: Author{Name: "Bob", Email: "bob@example.com", Date: fxUpdated},
			Timestamp: fxUpdated,
		}},
	}
	created := BranchTagEvent{
		Common:  fxCommon(EventBranchTagCreate),
		Ref:     "refs/tags/v0.2.0",
		Before:  "0000000000000000000000000000000000000000",
		After:   "2222222222222222222222222222222222222222",
		Created: true,
	}
	deleted := BranchTagEvent{
		Common:  fxCommon(EventBranchTagDelete),
		Ref:     "refs/heads/feat/proto",
		Before:  "2222222222222222222222222222222222222222",
		After:   "0000000000000000000000000000000000000000",
		Deleted: true,
	}
	prOpened := PullRequestOpenedEvent{Common: fxCommon(EventPullRequestOpened), Sender: fxSender(), PullRequest: fxPR()}
	prClosed := PullRequestClosedEvent{Common: fxCommon(EventPullRequestClosed), Sender: fxSender(), PullRequest: fxPR()}
	prMerged := PullRequestMergedEvent{Common: fxCommon(EventPullRequestMerged), Sender: fxSender(), PullRequest: fxPR()}
	review := PullRequestReviewEvent{
		Common:      fxCommon(EventPullRequestReview),
		Sender:      fxSender(),
		PullRequest: fxPR(),
		Review:      ReviewPayload{ID: 99, Author: User{Username: "alice"}, State: string(domain.ReviewStateApproved), Body: "LGTM", Comments: 3},
	}
	issueOpened := IssueOpenedEvent{Common: fxCommon(EventIssueOpened), Sender: fxSender(), Issue: fxIssue()}
	issueStatus := IssueStatusChangedEvent{Common: fxCommon(EventIssueStatusChanged), Sender: fxSender(), Issue: fxIssue(), OldStatus: "open", NewStatus: "in_progress"}
	issueClosed := IssueClosedEvent{Common: fxCommon(EventIssueClosed), Sender: fxSender(), Issue: fxIssue(), Resolution: "fixed"}
	issueComment := IssueCommentEvent{
		Common:  fxCommon(EventIssueComment),
		Sender:  fxSender(),
		Issue:   fxIssue(),
		Comment: CommentPayload{ID: 123, Body: "+1", Author: User{Username: "alice"}, CreatedAt: fxUpdated},
	}
	repoRenamed := RepositoryEvent{Common: fxCommon(EventRepository), Action: RepositoryEventActionRename}
	repoVisibility := RepositoryEvent{Common: fxCommon(EventRepositoryVisibilityChange), Action: RepositoryEventActionVisibilityChange}
	collab := CollaboratorEvent{
		Common:       fxCommon(EventCollaborator),
		Action:       CollaboratorEventAdded,
		AccessLevel:  domain.ReadWriteAccess,
		Collaborator: User{ID: 8, Username: "dave"},
	}

	issueStatusProto := issueEventToProto(issueStatus.Common, issueStatus.Sender, issueStatus.Issue, "status_changed")
	issueStatusProto.OldStatus = issueStatus.OldStatus
	issueStatusProto.NewStatus = issueStatus.NewStatus
	issueClosedProto := issueEventToProto(issueClosed.Common, issueClosed.Sender, issueClosed.Issue, "closed")
	issueClosedProto.Resolution = issueClosed.Resolution
	issueCommentProto := issueEventToProto(issueComment.Common, issueComment.Sender, issueComment.Issue, "commented")
	issueCommentProto.Comment = &combinev1.CommentInfo{
		Id:        idString(issueComment.Comment.ID),
		Body:      issueComment.Comment.Body,
		Author:    userToProto(issueComment.Comment.Author),
		CreatedAt: ts(issueComment.Comment.CreatedAt),
	}

	pushRenames := withRenames(map[string]string{"before": "before_sha", "after": "after_sha", "commits[].id": "commits[].sha"})
	refRenames := withRenames(map[string]string{"before": "before_sha", "after": "after_sha", "created": "action", "deleted": "action"})
	newRepoPushed := func() proto.Message { return &combinev1.RepoPushed{} }
	newRefChanged := func() proto.Message { return &combinev1.RefChanged{} }
	newPR := func() proto.Message { return &combinev1.PullRequestEvent{} }
	newIssue := func() proto.Message { return &combinev1.IssueEvent{} }
	newRepo := func() proto.Message { return &combinev1.RepositoryEvent{} }

	return []contractCase{
		{"push", push, EventPush, "", pushToProto(push), newRepoPushed, pushRenames},
		{"branch_tag_create", created, EventBranchTagCreate, "", refChangedToProto(created), newRefChanged, refRenames},
		{"branch_tag_delete", deleted, EventBranchTagDelete, "", refChangedToProto(deleted), newRefChanged, refRenames},
		{"pull_request_opened", prOpened, EventPullRequestOpened, "", pullRequestEventToProto(prOpened.Common, prOpened.Sender, prOpened.PullRequest, "opened"), newPR, commonRenames},
		{"pull_request_closed", prClosed, EventPullRequestClosed, "", pullRequestEventToProto(prClosed.Common, prClosed.Sender, prClosed.PullRequest, "closed"), newPR, commonRenames},
		{"pull_request_merged", prMerged, EventPullRequestMerged, "", pullRequestEventToProto(prMerged.Common, prMerged.Sender, prMerged.PullRequest, "merged"), newPR, commonRenames},
		{"pull_request_review", review, EventPullRequestReview, "", reviewEventToProto(review), func() proto.Message { return &combinev1.PullRequestReviewEvent{} }, commonRenames},
		{"issue_opened", issueOpened, EventIssueOpened, "", issueEventToProto(issueOpened.Common, issueOpened.Sender, issueOpened.Issue, "opened"), newIssue, commonRenames},
		{"issue_status_changed", issueStatus, EventIssueStatusChanged, "", issueStatusProto, newIssue, commonRenames},
		{"issue_closed", issueClosed, EventIssueClosed, "", issueClosedProto, newIssue, commonRenames},
		{"issue_comment", issueComment, EventIssueComment, "", issueCommentProto, newIssue, commonRenames},
		{"repository_renamed", repoRenamed, EventRepository, "renamed", repositoryEventToProto(t, repoRenamed), newRepo, commonRenames},
		{"repository_visibility_change", repoVisibility, EventRepositoryVisibilityChange, "visibility_changed", repositoryEventToProto(t, repoVisibility), newRepo, commonRenames},
		{"collaborator", collab, EventCollaborator, "added", collaboratorEventToProto(t, collab), func() proto.Message { return &combinev1.CollaboratorEvent{} }, commonRenames},
	}
}

// flattenKeys returns every object key path in a JSON document, with array
// elements written as "[]".
func flattenKeys(t *testing.T, raw []byte) map[string]bool {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	out := map[string]bool{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				out[p] = true
				walk(p, child)
			}
		case []any:
			for _, child := range x {
				walk(prefix+"[]", child)
			}
		}
	}
	walk("", v)
	return out
}

// Every 14 legacy repo webhook payloads maps onto one of the 7 combinev1
// Standard Webhooks payloads; this covers all of them.
func TestWebhookProto_CoversAllLegacyEvents(t *testing.T) {
	seen := map[Event]bool{}
	payloads := map[string]bool{}
	for _, tc := range contractCases(t) {
		seen[tc.event] = true
		payloads[string(tc.payload.ProtoReflect().Descriptor().FullName())] = true
	}
	for _, ev := range Events() {
		if !seen[ev] {
			t.Errorf("legacy event %q has no contract test case", ev)
		}
	}
	if len(payloads) != 7 {
		names := make([]string, 0, len(payloads))
		for n := range payloads {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Errorf("covered %d combinev1 payloads (%v), want 7", len(payloads), names)
	}
}

// Every legacy JSON field has a destination in the contract, either under
// the same key path or an explicit rename.
func TestWebhookProto_LegacyFieldsMapped(t *testing.T) {
	emitAll := protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}
	for _, tc := range contractCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			legacyRaw, err := json.Marshal(tc.legacy)
			if err != nil {
				t.Fatalf("json.Marshal legacy: %v", err)
			}
			protoRaw, err := emitAll.Marshal(tc.payload)
			if err != nil {
				t.Fatalf("protojson.Marshal: %v", err)
			}
			legacyKeys := flattenKeys(t, legacyRaw)
			protoKeys := flattenKeys(t, protoRaw)
			for k := range legacyKeys {
				target := k
				if r, ok := tc.renames[k]; ok {
					if r == "" {
						continue
					}
					target = r
				}
				if !protoKeys[target] {
					t.Errorf("legacy key %q has no contract field %q", k, target)
				}
			}
		})
	}
}

func TestWebhookProto_StandardWebhookRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 8, 34, 0, time.UTC)
	for _, tc := range contractCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			typ := standardWebhookType(t, tc.event, tc.action)
			raw, err := wire.MarshalStandardWebhook(typ, at, tc.payload)
			if err != nil {
				t.Fatalf("MarshalStandardWebhook: %v", err)
			}

			dst := tc.newDst()
			gotType, gotAt, err := wire.UnmarshalStandardWebhook(raw, dst)
			if err != nil {
				t.Fatalf("UnmarshalStandardWebhook: %v", err)
			}
			if gotType != typ {
				t.Errorf("type = %q, want %q", gotType, typ)
			}
			if !gotAt.Equal(at) {
				t.Errorf("timestamp = %v, want %v", gotAt, at)
			}
			if !proto.Equal(dst, tc.payload) {
				t.Fatalf("payload round-trip mismatch:\n got %v\nwant %v", dst, tc.payload)
			}

			var env struct {
				Type      string                     `json:"type"`
				Timestamp string                     `json:"timestamp"`
				Data      map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				t.Fatalf("decode envelope: %v", err)
			}
			if env.Timestamp != "2026-12-17T09:08:34Z" {
				t.Errorf("envelope timestamp = %q", env.Timestamp)
			}
			if string(env.Data["meta"]) != `{"source":"combine","subject":"combine"}` {
				t.Errorf("data.meta = %s", env.Data["meta"])
			}
			for k := range flattenKeys(t, raw) {
				if strings.ContainsAny(k, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
					t.Errorf("key %q is not snake_case", k)
				}
			}
		})
	}
}

// Non-breaking invariant: legacy webhook delivery keeps its JSON shape
// (string event name, integer IDs and numbers).
func TestWebhookProto_LegacyWireUnchanged(t *testing.T) {
	ev := PullRequestReviewEvent{
		Common:      fxCommon(EventPullRequestReview),
		Sender:      fxSender(),
		PullRequest: fxPR(),
		Review:      ReviewPayload{ID: 99, State: "approved", Comments: 3},
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m struct {
		Event       string         `json:"event"`
		Repository  map[string]any `json:"repository"`
		PullRequest map[string]any `json:"pull_request"`
		Review      map[string]any `json:"review"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if m.Event != "pull_request_review" {
		t.Errorf("event = %q, want %q", m.Event, "pull_request_review")
	}
	for name, v := range map[string]any{"repository.id": m.Repository["id"], "pull_request.number": m.PullRequest["number"], "review.id": m.Review["id"]} {
		if _, ok := v.(float64); !ok {
			t.Errorf("legacy %s = %#v, want a JSON number", name, v)
		}
	}
}
