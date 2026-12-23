package domain

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Contract tests between Combine's upstream event feed types and the shared
// workfort.combine.v1 Protobuf contract (github.com/Work-Fort/Proto v0.2.0).
//
// The legacy feed (GET /api/v1/repos/{repo}/upstream/events) keeps its wire
// format: integer seq/number/run_id/run_attempt. These tests pin the 1:1
// field mapping so the feed can later be served as ProtoJSON without loss.

func upstreamEventToProto(e *UpstreamEvent) *combinev1.UpstreamEvent {
	pe := &combinev1.UpstreamEvent{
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
	}
	if e.RunID != 0 {
		pe.RunId = strconv.FormatInt(e.RunID, 10)
	}
	if !e.OccurredAt.IsZero() {
		pe.OccurredAt = timestamppb.New(e.OccurredAt)
	}
	if !e.RecordedAt.IsZero() {
		pe.RecordedAt = timestamppb.New(e.RecordedAt)
	}
	return pe
}

func upstreamEventFromProto(t *testing.T, pe *combinev1.UpstreamEvent) *UpstreamEvent {
	t.Helper()
	e := &UpstreamEvent{
		Seq:               pe.GetSeq(),
		ID:                pe.GetId(),
		Source:            pe.GetSource(),
		Repo:              pe.GetRepo(),
		UpstreamRepo:      pe.GetUpstreamRepo(),
		Type:              pe.GetType(),
		Action:            pe.GetAction(),
		Result:            pe.GetResult(),
		Backfill:          pe.GetBackfill(),
		Actor:             pe.GetActor(),
		AuthorAssociation: pe.GetAuthorAssociation(),
		URL:               pe.GetUrl(),
		Title:             pe.GetTitle(),
		CommitSHA:         pe.GetCommitSha(),
		Branch:            pe.GetBranch(),
		HeadRepo:          pe.GetHeadRepo(),
		TargetBranch:      pe.GetTargetBranch(),
		Number:            int64(pe.GetNumber()),
		RunAttempt:        int64(pe.GetRunAttempt()),
		Tag:               pe.GetTag(),
	}
	if s := pe.GetRunId(); s != "" {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("parse run_id %q: %v", s, err)
		}
		e.RunID = id
	}
	if pe.OccurredAt != nil {
		e.OccurredAt = pe.GetOccurredAt().AsTime()
	}
	if pe.RecordedAt != nil {
		e.RecordedAt = pe.GetRecordedAt().AsTime()
	}
	return e
}

func upstreamEventPageToProto(p *UpstreamEventPage) *combinev1.UpstreamEventPage {
	pp := &combinev1.UpstreamEventPage{
		FeedId:    p.FeedID,
		NextAfter: p.NextAfter,
		OldestSeq: p.OldestSeq,
		LatestSeq: p.LatestSeq,
		HasMore:   p.HasMore,
	}
	for _, e := range p.Events {
		pp.Events = append(pp.Events, upstreamEventToProto(e))
	}
	return pp
}

func upstreamEventPageFromProto(t *testing.T, pp *combinev1.UpstreamEventPage) *UpstreamEventPage {
	t.Helper()
	p := &UpstreamEventPage{
		FeedID:    pp.GetFeedId(),
		NextAfter: pp.GetNextAfter(),
		OldestSeq: pp.GetOldestSeq(),
		LatestSeq: pp.GetLatestSeq(),
		HasMore:   pp.GetHasMore(),
	}
	for _, pe := range pp.GetEvents() {
		p.Events = append(p.Events, upstreamEventFromProto(t, pe))
	}
	return p
}

func sampleUpstreamEvents() []*UpstreamEvent {
	occurred := time.Date(2026, 12, 17, 9, 8, 34, 526820803, time.UTC)
	recorded := occurred.Add(1500 * time.Millisecond)
	base := func(seq int64, typ, action string) UpstreamEvent {
		return UpstreamEvent{
			Seq:               seq,
			Source:            "github",
			Repo:              "combine",
			UpstreamRepo:      "Work-Fort/Combine",
			Type:              typ,
			Action:            action,
			OccurredAt:        occurred,
			RecordedAt:        recorded,
			Actor:             "octocat",
			AuthorAssociation: "MEMBER",
		}
	}

	issue := base(1, "issue", "opened")
	issue.ID = "github:issue:7:opened"
	issue.Number = 7
	issue.Title = "Bug"
	issue.URL = "https://github.com/Work-Fort/Combine/issues/7"

	pr := base(2, "pull_request", "merged")
	pr.ID = "github:pr:42:merged"
	pr.Number = 42
	pr.Title = "feat: thing"
	pr.Branch = "feat/thing"
	pr.HeadRepo = "someone/Combine"
	pr.TargetBranch = "release/1.x"
	pr.CommitSHA = "0123456789abcdef0123456789abcdef01234567"
	pr.URL = "https://github.com/Work-Fort/Combine/pull/42"

	review := base(3, "pull_request_review", "submitted")
	review.ID = "github:review:42:9001"
	review.Number = 42
	review.Result = "approved"

	run := base(4, "workflow_run", "completed")
	run.ID = "github:run:9876543210123:2"
	run.Result = "success"
	run.Branch = "master"
	run.CommitSHA = "89abcdef0123456789abcdef0123456789abcdef"
	run.RunID = 9876543210123 // larger than 2^32
	run.RunAttempt = 2
	run.Backfill = true

	ci := base(5, "ci", "failed")
	ci.ID = "github:ci:89abcdef:deadbeef:1"
	ci.Result = "failure"
	ci.CommitSHA = "89abcdef0123456789abcdef0123456789abcdef"
	ci.RunID = 1

	release := base(1<<40, "release", "published")
	release.ID = "github:release:v0.2.0"
	release.Tag = "v0.2.0"
	release.URL = "https://github.com/Work-Fort/Combine/releases/tag/v0.2.0"

	return []*UpstreamEvent{&issue, &pr, &review, &run, &ci, &release}
}

// jsonKeys returns the JSON object keys produced by encoding/json for v.
func jsonKeys(t *testing.T, v any) map[string]json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	return m
}

func protoFieldNames(md protoreflect.MessageDescriptor) map[string]bool {
	names := map[string]bool{}
	fields := md.Fields()
	for i := range fields.Len() {
		names[string(fields.Get(i).Name())] = true
	}
	return names
}

// Every legacy JSON key of the feed types must have a same-named field in the
// Proto contract, so the mapping is 1:1 by name.
func TestUpstreamEventProto_FieldNamesMatch(t *testing.T) {
	cases := []struct {
		name   string
		legacy any
		md     protoreflect.MessageDescriptor
	}{
		{"UpstreamEvent", UpstreamEvent{}, (&combinev1.UpstreamEvent{}).ProtoReflect().Descriptor()},
		{"UpstreamEventPage", UpstreamEventPage{}, (&combinev1.UpstreamEventPage{}).ProtoReflect().Descriptor()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fields := protoFieldNames(tc.md)
			rt := reflect.TypeOf(tc.legacy)
			for i := range rt.NumField() {
				key, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
				if !fields[key] {
					t.Errorf("legacy field %s (json %q) has no %s field in %s", rt.Field(i).Name, key, key, tc.md.FullName())
				}
			}
		})
	}
}

func TestUpstreamEventProto_RoundTrip(t *testing.T) {
	for _, e := range sampleUpstreamEvents() {
		t.Run(e.Type, func(t *testing.T) {
			pe := upstreamEventToProto(e)
			raw, err := wire.Marshal(pe)
			if err != nil {
				t.Fatalf("wire.Marshal: %v", err)
			}

			var decoded combinev1.UpstreamEvent
			if err := wire.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("wire.Unmarshal: %v", err)
			}
			if !proto.Equal(pe, &decoded) {
				t.Fatalf("proto round-trip mismatch:\n got %v\nwant %v", &decoded, pe)
			}
			if got := upstreamEventFromProto(t, &decoded); !reflect.DeepEqual(got, e) {
				t.Fatalf("domain round-trip mismatch:\n got %+v\nwant %+v", got, e)
			}

			// ProtoJSON: int64 seq and string run_id are JSON strings; number
			// and run_attempt (uint32) stay JSON numbers; timestamps are RFC 3339.
			var m map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatalf("decode ProtoJSON: %v", err)
			}
			if want := `"` + strconv.FormatInt(e.Seq, 10) + `"`; string(m["seq"]) != want {
				t.Errorf("seq = %s, want %s", m["seq"], want)
			}
			if e.RunID != 0 {
				if want := `"` + strconv.FormatInt(e.RunID, 10) + `"`; string(m["run_id"]) != want {
					t.Errorf("run_id = %s, want %s", m["run_id"], want)
				}
			}
			if e.Number != 0 && string(m["number"]) != strconv.FormatInt(e.Number, 10) {
				t.Errorf("number = %s, want %d", m["number"], e.Number)
			}
			if e.RunAttempt != 0 && string(m["run_attempt"]) != strconv.FormatInt(e.RunAttempt, 10) {
				t.Errorf("run_attempt = %s, want %d", m["run_attempt"], e.RunAttempt)
			}
			if want := `"` + e.OccurredAt.Format(time.RFC3339Nano) + `"`; string(m["occurred_at"]) != want {
				t.Errorf("occurred_at = %s, want %s", m["occurred_at"], want)
			}
			for k := range m {
				if strings.ContainsAny(k, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
					t.Errorf("ProtoJSON key %q is not snake_case", k)
				}
			}
		})
	}
}

// The legacy JSON (minus run_id, which is an integer on the legacy wire and a
// string in the contract) decodes directly into the Proto contract.
func TestUpstreamEventProto_LegacyJSONDecodes(t *testing.T) {
	for _, e := range sampleUpstreamEvents() {
		t.Run(e.Type, func(t *testing.T) {
			m := jsonKeys(t, e)
			delete(m, "run_id")
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			var decoded combinev1.UpstreamEvent
			if err := wire.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("wire.Unmarshal legacy JSON: %v", err)
			}
			want := upstreamEventToProto(e)
			want.RunId = ""
			if !proto.Equal(want, &decoded) {
				t.Fatalf("legacy decode mismatch:\n got %v\nwant %v", &decoded, want)
			}
		})
	}
}

func TestUpstreamEventPageProto_RoundTrip(t *testing.T) {
	page := &UpstreamEventPage{
		Events:    sampleUpstreamEvents(),
		FeedID:    "feed_0123",
		NextAfter: 1 << 40,
		OldestSeq: 1,
		LatestSeq: 1<<40 + 5,
		HasMore:   true,
	}
	pp := upstreamEventPageToProto(page)
	raw, err := wire.Marshal(pp)
	if err != nil {
		t.Fatalf("wire.Marshal: %v", err)
	}
	var decoded combinev1.UpstreamEventPage
	if err := wire.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("wire.Unmarshal: %v", err)
	}
	if !proto.Equal(pp, &decoded) {
		t.Fatalf("proto round-trip mismatch")
	}
	if got := upstreamEventPageFromProto(t, &decoded); !reflect.DeepEqual(got, page) {
		t.Fatalf("domain round-trip mismatch:\n got %+v\nwant %+v", got, page)
	}

	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode ProtoJSON: %v", err)
	}
	for key, want := range map[string]int64{"next_after": page.NextAfter, "oldest_seq": page.OldestSeq, "latest_seq": page.LatestSeq} {
		if got := string(m[key]); got != `"`+strconv.FormatInt(want, 10)+`"` {
			t.Errorf("%s = %s, want JSON string %q", key, got, strconv.FormatInt(want, 10))
		}
	}
	if string(m["feed_id"]) != `"feed_0123"` || string(m["has_more"]) != "true" {
		t.Errorf("feed_id/has_more = %s/%s", m["feed_id"], m["has_more"])
	}
}

// Non-breaking invariant: the legacy feed JSON keeps integer seq, number,
// run_id, run_attempt and cursors.
func TestUpstreamEvent_LegacyWireUnchanged(t *testing.T) {
	e := sampleUpstreamEvents()[3] // workflow_run
	m := jsonKeys(t, e)
	for key, want := range map[string]int64{"seq": e.Seq, "number": e.Number, "run_id": e.RunID, "run_attempt": e.RunAttempt} {
		if got := string(m[key]); got != strconv.FormatInt(want, 10) {
			t.Errorf("legacy %s = %s, want JSON integer %d", key, got, want)
		}
	}
	pm := jsonKeys(t, &UpstreamEventPage{NextAfter: 9, OldestSeq: 1, LatestSeq: 9, Events: []*UpstreamEvent{}})
	for key, want := range map[string]string{"next_after": "9", "oldest_seq": "1", "latest_seq": "9"} {
		if got := string(pm[key]); got != want {
			t.Errorf("legacy page %s = %s, want %s", key, got, want)
		}
	}
}
