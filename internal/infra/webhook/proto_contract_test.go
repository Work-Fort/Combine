package webhook

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Contract tests between Combine's native repository webhook payloads and the
// workfort.combine.v1 Standard Webhooks payloads (github.com/Work-Fort/Proto
// v0.2.0). These tests pin how every legacy field maps onto the contract, so a
// webhook can switch to the standard format without losing data.

// --- fixtures ---------------------------------------------------------------

var (
	fxCreated = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fxUpdated = time.Date(2026, 12, 17, 9, 8, 34, 526820000, time.UTC)
	fxClosed  = fxUpdated.Add(time.Hour)
)

func fxCommon(ev domain.WebhookEventType) Common {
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
	legacy  domain.WebhookMessage
	event   domain.WebhookEventType
	typ     string // expected Standard Webhooks type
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
		Common: fxCommon(domain.WebhookEventPush),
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
		Common:  fxCommon(domain.WebhookEventBranchTagCreate),
		Ref:     "refs/tags/v0.2.0",
		Before:  "0000000000000000000000000000000000000000",
		After:   "2222222222222222222222222222222222222222",
		Created: true,
	}
	deleted := BranchTagEvent{
		Common:  fxCommon(domain.WebhookEventBranchTagDelete),
		Ref:     "refs/heads/feat/proto",
		Before:  "2222222222222222222222222222222222222222",
		After:   "0000000000000000000000000000000000000000",
		Deleted: true,
	}
	prOpened := PullRequestOpenedEvent{Common: fxCommon(domain.WebhookEventPullRequestOpened), Sender: fxSender(), PullRequest: fxPR()}
	prClosed := PullRequestClosedEvent{Common: fxCommon(domain.WebhookEventPullRequestClosed), Sender: fxSender(), PullRequest: fxPR()}
	prMerged := PullRequestMergedEvent{Common: fxCommon(domain.WebhookEventPullRequestMerged), Sender: fxSender(), PullRequest: fxPR()}
	review := PullRequestReviewEvent{
		Common:      fxCommon(domain.WebhookEventPullRequestReview),
		Sender:      fxSender(),
		PullRequest: fxPR(),
		Review:      ReviewPayload{ID: 99, Author: User{Username: "alice"}, State: string(domain.ReviewStateApproved), Body: "LGTM", Comments: 3},
	}
	issueOpened := IssueOpenedEvent{Common: fxCommon(domain.WebhookEventIssueOpened), Sender: fxSender(), Issue: fxIssue()}
	issueStatus := IssueStatusChangedEvent{Common: fxCommon(domain.WebhookEventIssueStatusChanged), Sender: fxSender(), Issue: fxIssue(), OldStatus: "open", NewStatus: "in_progress"}
	issueClosed := IssueClosedEvent{Common: fxCommon(domain.WebhookEventIssueClosed), Sender: fxSender(), Issue: fxIssue(), Resolution: "fixed"}
	issueComment := IssueCommentEvent{
		Common:  fxCommon(domain.WebhookEventIssueComment),
		Sender:  fxSender(),
		Issue:   fxIssue(),
		Comment: CommentPayload{ID: 123, Body: "+1", Author: User{Username: "alice"}, CreatedAt: fxUpdated},
	}
	repoRenamed := RepositoryEvent{Common: fxCommon(domain.WebhookEventRepository), Action: RepositoryEventActionRename}
	repoVisibility := RepositoryEvent{Common: fxCommon(domain.WebhookEventRepositoryVisibilityChange), Action: RepositoryEventActionVisibilityChange}
	collab := CollaboratorEvent{
		Common:       fxCommon(domain.WebhookEventCollaborator),
		Action:       CollaboratorEventAdded,
		AccessLevel:  domain.ReadWriteAccess,
		Collaborator: User{ID: 8, Username: "dave"},
	}

	pushRenames := withRenames(map[string]string{"before": "before_sha", "after": "after_sha", "commits[].id": "commits[].sha"})
	refRenames := withRenames(map[string]string{"before": "before_sha", "after": "after_sha", "created": "action", "deleted": "action"})
	newRepoPushed := func() proto.Message { return &combinev1.RepoPushed{} }
	newRefChanged := func() proto.Message { return &combinev1.RefChanged{} }
	newPR := func() proto.Message { return &combinev1.PullRequestEvent{} }
	newIssue := func() proto.Message { return &combinev1.IssueEvent{} }
	newRepo := func() proto.Message { return &combinev1.RepositoryEvent{} }

	toProto := func(p domain.WebhookMessage) proto.Message {
		t.Helper()
		_, msg, err := eventToProto(p)
		if err != nil {
			t.Fatalf("eventToProto(%T): %v", p, err)
		}
		return msg
	}

	return []contractCase{
		{"push", push, domain.WebhookEventPush, "repo.pushed", toProto(push), newRepoPushed, pushRenames},
		{"branch_tag_create", created, domain.WebhookEventBranchTagCreate, "repo.ref.created", toProto(created), newRefChanged, refRenames},
		{"branch_tag_delete", deleted, domain.WebhookEventBranchTagDelete, "repo.ref.deleted", toProto(deleted), newRefChanged, refRenames},
		{"pull_request_opened", prOpened, domain.WebhookEventPullRequestOpened, "pull_request.opened", toProto(prOpened), newPR, commonRenames},
		{"pull_request_closed", prClosed, domain.WebhookEventPullRequestClosed, "pull_request.closed", toProto(prClosed), newPR, commonRenames},
		{"pull_request_merged", prMerged, domain.WebhookEventPullRequestMerged, "pull_request.merged", toProto(prMerged), newPR, commonRenames},
		{"pull_request_review", review, domain.WebhookEventPullRequestReview, "pull_request.review.submitted", toProto(review), func() proto.Message { return &combinev1.PullRequestReviewEvent{} }, commonRenames},
		{"issue_opened", issueOpened, domain.WebhookEventIssueOpened, "issue.opened", toProto(issueOpened), newIssue, commonRenames},
		{"issue_status_changed", issueStatus, domain.WebhookEventIssueStatusChanged, "issue.status_changed", toProto(issueStatus), newIssue, commonRenames},
		{"issue_closed", issueClosed, domain.WebhookEventIssueClosed, "issue.closed", toProto(issueClosed), newIssue, commonRenames},
		{"issue_comment", issueComment, domain.WebhookEventIssueComment, "issue.commented", toProto(issueComment), newIssue, commonRenames},
		{"repository_renamed", repoRenamed, domain.WebhookEventRepository, "repo.renamed", toProto(repoRenamed), newRepo, commonRenames},
		{"repository_visibility_change", repoVisibility, domain.WebhookEventRepositoryVisibilityChange, "repo.visibility_changed", toProto(repoVisibility), newRepo, commonRenames},
		{"collaborator", collab, domain.WebhookEventCollaborator, "repo.collaborator.added", toProto(collab), func() proto.Message { return &combinev1.CollaboratorEvent{} }, commonRenames},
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
	seen := map[domain.WebhookEventType]bool{}
	payloads := map[string]bool{}
	for _, tc := range contractCases(t) {
		seen[tc.event] = true
		payloads[string(tc.payload.ProtoReflect().Descriptor().FullName())] = true
	}
	for _, ev := range domain.WebhookEvents() {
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
			typ := tc.typ
			raw, err := MarshalStandardWebhook(tc.legacy, at)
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
		Common:      fxCommon(domain.WebhookEventPullRequestReview),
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

type unknownPayload struct{ Common }

// Events outside the contract are refused, not sent half-converted.
func TestWebhookProto_UnknownEventsRefused(t *testing.T) {
	for _, tc := range []struct {
		name         string
		payload      domain.WebhookMessage
		invalidEvent bool
	}{
		{"nil payload", nil, true},
		{"unknown payload type", unknownPayload{fxCommon(domain.WebhookEventPush)}, true},
		{"unknown event", PushEvent{Common: fxCommon(domain.WebhookEventType(99))}, true},
		{"unknown repository action", RepositoryEvent{Common: fxCommon(domain.WebhookEventRepository), Action: "archive"}, false},
		{"unknown collaborator action", CollaboratorEvent{Common: fxCommon(domain.WebhookEventCollaborator), Action: "promoted"}, false},
		{"unknown access level", CollaboratorEvent{Common: fxCommon(domain.WebhookEventCollaborator), Action: CollaboratorEventAdded, AccessLevel: 99}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := MarshalStandardWebhook(tc.payload, fxUpdated)
			if err == nil {
				t.Fatalf("got body %s, want an error", raw)
			}
			if tc.invalidEvent && !errors.Is(err, domain.ErrInvalidWebhookEvent) {
				t.Errorf("err = %v, want domain.ErrInvalidWebhookEvent", err)
			}
		})
	}
}
