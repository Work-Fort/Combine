package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The event feed is read from plain JSON and from ProtoJSON, with the same
// table for both.
func TestReposEventsCLI_BothFormats(t *testing.T) {
	at := timestamppb.New(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	protoJSON := func(p *combinev1.UpstreamEventPage) string {
		t.Helper()
		raw, err := wire.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	header := []string{"SEQ", "TIME", "EVENT", "RESULT", "REF", "ACTOR", "TITLE"}

	cases := []struct {
		name, plain, proto string
		// Substrings showing that the two inputs really differ.
		plainHas, protoHas string
		want               [][]string
	}{
		{
			name: "rows",
			plain: `{"events":[
				{"seq":41,"id":"a","type":"workflow_run","action":"completed","result":"success","occurred_at":"2026-12-15T12:00:00Z","recorded_at":"2026-12-15T12:00:00Z","backfill":false,"actor":"octocat","title":"CI","branch":"master","number":0,"run_id":9876543210123,"run_attempt":2,"tag":""},
				{"seq":42,"id":"b","type":"pull_request","action":"merged","result":"","occurred_at":"2026-12-15T12:00:00Z","recorded_at":"2026-12-15T12:00:00Z","backfill":false,"actor":"octocat","title":"Thing","branch":"feat/thing","target_branch":"release/1.x","number":7,"run_id":0,"run_attempt":0,"tag":""},
				{"seq":1099511627776,"id":"c","type":"release","action":"published","result":"","occurred_at":"2026-12-15T12:00:00Z","recorded_at":"2026-12-15T12:00:00Z","backfill":false,"actor":"octocat","title":"","branch":"","number":0,"run_id":0,"run_attempt":0,"tag":"v1.2.3"}
				],"feed_id":"f","next_after":1099511627776,"oldest_seq":1,"latest_seq":1099511627777,"has_more":true}`,
			proto: protoJSON(&combinev1.UpstreamEventPage{
				Events: []*combinev1.UpstreamEvent{
					{Seq: 41, Id: "a", Type: "workflow_run", Action: "completed", Result: "success", OccurredAt: at, RecordedAt: at, Actor: "octocat", Title: "CI", Branch: "master", RunId: "9876543210123", RunAttempt: 2},
					{Seq: 42, Id: "b", Type: "pull_request", Action: "merged", OccurredAt: at, RecordedAt: at, Actor: "octocat", Title: "Thing", Branch: "feat/thing", TargetBranch: "release/1.x", Number: 7},
					{Seq: 1 << 40, Id: "c", Type: "release", Action: "published", OccurredAt: at, RecordedAt: at, Actor: "octocat", Tag: "v1.2.3"},
				},
				FeedId: "f", NextAfter: 1 << 40, OldestSeq: 1, LatestSeq: 1<<40 + 1, HasMore: true,
			}),
			plainHas: `"run_id":9876543210123`,
			protoHas: `"9876543210123"`,
			want: [][]string{
				header,
				{"41", "2026-12-15T12:00:00Z", "workflow_run.completed", "success", "master", "octocat", "CI"},
				{"42", "2026-12-15T12:00:00Z", "pull_request.merged", "#7 -> release/1.x", "octocat", "Thing"},
				{"1099511627776", "2026-12-15T12:00:00Z", "release.published", "v1.2.3", "octocat"},
				{"more", "events:", "--after", "1099511627776"},
			},
		},
		{
			name:     "empty page",
			plain:    `{"events":[],"feed_id":"","next_after":0,"oldest_seq":0,"latest_seq":0,"has_more":false}`,
			proto:    protoJSON(&combinev1.UpstreamEventPage{}),
			plainHas: `"events":[]`,
			protoHas: `{}`,
			want:     [][]string{header},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.plain, tc.plainHas) || !strings.Contains(tc.proto, tc.protoHas) {
				t.Fatalf("inputs are not in the expected formats:\nplain: %s\nproto: %s", tc.plain, tc.proto)
			}
			run := func(body string) string {
				t.Helper()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write([]byte(body))
				}))
				defer srv.Close()
				t.Setenv("COMBINE_SERVER_URL", srv.URL)
				t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
				out, err := runCLICmd(t, NewReposCmd(), "", "events", "org/app")
				if err != nil {
					t.Fatalf("repos events: %v\nbody: %s", err, body)
				}
				return out
			}
			plain, proto := run(tc.plain), run(tc.proto)
			if plain != proto {
				t.Errorf("tables differ:\nplain:\n%s\nproto:\n%s", plain, proto)
			}
			lines := strings.Split(strings.TrimSpace(plain), "\n")
			if len(lines) != len(tc.want) {
				t.Fatalf("got %d lines, want %d:\n%s", len(lines), len(tc.want), plain)
			}
			for i, want := range tc.want {
				if got := strings.Join(strings.Fields(lines[i]), " "); got != strings.Join(want, " ") {
					t.Errorf("line %d = %q, want %q", i, got, strings.Join(want, " "))
				}
			}
		})
	}
}
