package web

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
)

// eventPageStore answers with a fixed page of events.
type eventPageStore struct {
	domain.Store
	page *domain.UpstreamEventPage
}

func (s *eventPageStore) ListUpstreamEvents(context.Context, int64, int64, int) (*domain.UpstreamEventPage, error) {
	return s.page, nil
}

// eventFeed returns a function that reads the feed of org/app, as sent and
// decoded.
func eventFeed(t *testing.T, st domain.Store) func(query string) (string, *combinev1.UpstreamEventPage) {
	t.Helper()
	call := newPolicyAPIOn(t, st, policy.Bootstrap{Admins: []string{"root"}}, log.Default())
	if code, resp := call("root", "POST", "/repos", `{"name":"org/app"}`); code != 201 {
		t.Fatalf("create repo = %d: %s", code, resp)
	}
	return func(query string) (string, *combinev1.UpstreamEventPage) {
		t.Helper()
		code, resp := call("root", "GET", "/repos/org/app/upstream/events"+query, "")
		var page combinev1.UpstreamEventPage
		if err := wire.Unmarshal([]byte(resp), &page); err != nil || code != 200 {
			t.Fatalf("events%s = %d, %v: %s", query, code, err, resp)
		}
		return resp, &page
	}
}

func rawFields(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return m
}

func rawEvents(t *testing.T, resp string) []map[string]json.RawMessage {
	t.Helper()
	var events []map[string]json.RawMessage
	if err := json.Unmarshal(rawFields(t, []byte(resp))["events"], &events); err != nil {
		t.Fatalf("%v: %s", err, resp)
	}
	return events
}

func wantRaw(t *testing.T, got map[string]json.RawMessage, want map[string]string) {
	t.Helper()
	for key, val := range want {
		if string(got[key]) != val {
			t.Errorf("%s = %s, want %s", key, got[key], val)
		}
	}
}

// Every field of the domain types is sent, under its own name and with its
// value, so a field added later can't be forgotten.
func TestUpstreamEventAnswerHasEveryField(t *testing.T) {
	check := func(t *testing.T, src reflect.Value, answer proto.Message) {
		t.Helper()
		body, err := wire.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		sent := rawFields(t, body)
		if len(sent) != src.NumField() {
			t.Errorf("%d fields sent, want %d: %s", len(sent), src.NumField(), body)
		}
		for i := range src.NumField() {
			key, _, _ := strings.Cut(src.Type().Field(i).Tag.Get("json"), ",")
			if key == "events" {
				continue
			}
			want, err := json.Marshal(src.Field(i).Interface())
			if err != nil {
				t.Fatal(err)
			}
			// 64-bit integers are strings, but number and run_attempt are 32-bit.
			if src.Field(i).Kind() == reflect.Int64 && key != "number" && key != "run_attempt" {
				want = []byte(strconv.Quote(string(want)))
			}
			if string(sent[key]) != string(want) {
				t.Errorf("%s = %s, want %s", key, sent[key], want)
			}
		}
	}
	// Different values, so that two swapped fields are noticed.
	var event domain.UpstreamEvent
	v := reflect.ValueOf(&event).Elem()
	for i := range v.NumField() {
		switch f := v.Field(i); f.Interface().(type) {
		case int64:
			f.SetInt(int64(100 + i))
		case string:
			f.SetString("value-" + strconv.Itoa(i))
		case bool:
			f.SetBool(true)
		case time.Time:
			f.Set(reflect.ValueOf(time.Date(2026, 12, 17, 9, 8, i, 526820803, time.UTC)))
		default:
			t.Fatalf("no value for %s", v.Type().Field(i).Name)
		}
	}
	page := domain.UpstreamEventPage{Events: []*domain.UpstreamEvent{&event}, FeedID: "feed", NextAfter: 1, OldestSeq: 2, LatestSeq: 3, HasMore: true}
	check(t, v, upstreamEventAnswer(&event))
	check(t, reflect.ValueOf(page), upstreamEventPageAnswer(&page))
}

// Stored events are sent as ProtoJSON, page by page.
func TestUpstreamEventsAPI_RowsAndPaging(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	read := eventFeed(t, st)
	repo, err := st.GetRepoByName(ctx, "org/app")
	if err != nil {
		t.Fatal(err)
	}
	feed, err := st.EnsureUpstreamFeed(ctx, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if err := st.CommitUpstreamPoll(ctx, &domain.UpstreamPollCommit{
		Feed: feed, State: &domain.UpstreamPollState{Source: "test"}, RecordedAt: at.Add(time.Minute),
		Events: []*domain.UpstreamEvent{
			{
				ID: "github:pr:42:merged", Source: "github", UpstreamRepo: "acme/app", Type: "pull_request", Action: "merged", OccurredAt: at,
				Actor: "octocat", Title: "Thing", Branch: "feat/thing", HeadRepo: "fork/app", TargetBranch: "release/1.x", Number: 42,
				UpstreamRepoID: "11", HeadRepoID: "12", MergeSHA: "abc123",
			},
			{ID: "github:run:9:2:completed", Source: "github", Type: "workflow_run", Action: "completed", Result: "success", OccurredAt: at, RunID: 1<<53 + 1, RunAttempt: 2, Backfill: true},
			{ID: "github:release:1:published", Source: "github", Type: "release", Action: "published", OccurredAt: at, Tag: "v1.2.3"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	resp, first := read("?limit=2")
	wantRaw(t, rawFields(t, []byte(resp)), map[string]string{
		"feed_id": strconv.Quote(feed.FeedID), "next_after": `"2"`, "oldest_seq": `"1"`, "latest_seq": `"3"`, "has_more": "true",
	})
	events := rawEvents(t, resp)
	if len(events) != 2 {
		t.Fatalf("first page = %s", resp)
	}
	wantRaw(t, events[0], map[string]string{
		"seq": `"1"`, "id": `"github:pr:42:merged"`, "repo": `"org/app"`, "branch": `"feat/thing"`, "target_branch": `"release/1.x"`, "number": "42",
		"occurred_at": `"2026-12-15T12:00:00Z"`, "recorded_at": `"2026-12-15T12:01:00Z"`,
		"upstream_repo_id": `"11"`, "head_repo_id": `"12"`, "merge_sha": `"abc123"`,
	})
	wantRaw(t, events[1], map[string]string{"seq": `"2"`, "run_id": `"9007199254740993"`, "run_attempt": "2", "backfill": "true"})
	for _, key := range []string{"run_id", "run_attempt", "tag", "result"} {
		if val, sent := events[0][key]; sent {
			t.Errorf("empty %s is sent as %s", key, val)
		}
	}

	resp, last := read("?limit=2&after=" + strconv.FormatInt(first.GetNextAfter(), 10))
	if len(last.GetEvents()) != 1 || last.GetEvents()[0].GetTag() != "v1.2.3" || last.GetNextAfter() != 3 || last.GetHasMore() {
		t.Errorf("last page = %s", resp)
	}
	resp, end := read("?after=3")
	if len(end.GetEvents()) != 0 || end.GetNextAfter() != 3 || end.GetLatestSeq() != 3 || end.GetHasMore() {
		t.Errorf("page after the last event = %s", resp)
	}
}

// 2^53+1 is the first integer that a float64 can't hold.
func TestUpstreamEventsAPI_LargeNumbers(t *testing.T) {
	const big = 1<<53 + 1
	page := &domain.UpstreamEventPage{
		Events: []*domain.UpstreamEvent{{Seq: big, RunID: big + 2}},
		FeedID: "feed", NextAfter: big, OldestSeq: big, LatestSeq: 1<<63 - 1, HasMore: true,
	}
	resp, got := eventFeed(t, &eventPageStore{openTestStore(t), page})("")
	wantRaw(t, rawFields(t, []byte(resp)), map[string]string{
		"next_after": `"9007199254740993"`, "oldest_seq": `"9007199254740993"`, "latest_seq": `"9223372036854775807"`,
	})
	wantRaw(t, rawEvents(t, resp)[0], map[string]string{"seq": `"9007199254740993"`, "run_id": `"9007199254740995"`})
	if e := got.GetEvents()[0]; e.GetSeq() != big || e.GetRunId() != "9007199254740995" || got.GetNextAfter() != big {
		t.Errorf("decoded page = %v", got)
	}
}
