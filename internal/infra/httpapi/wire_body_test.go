package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"charm.land/log/v2"
	"google.golang.org/protobuf/proto"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// Each body decodes the same as Flow sends it today (plain JSON, with empty
// fields) and as the wire helpers write it (without them).
func TestRepoAPIBodies(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		plain string
		want  proto.Message
	}{
		{
			`{"title":"T","body":"","labels":["bug"],"assignee_id":"u1"}`,
			&combinev1.CreateIssueRequest{Title: "T", Labels: []string{"bug"}, AssigneeId: proto.String("u1")},
		},
		{`{"title":"T","body":"","labels":null,"assignee_id":null}`, &combinev1.CreateIssueRequest{Title: "T"}},
		{
			`{"title":"T","body":"","status":"closed","resolution":"done","labels":["a","b"],"assignee_id":"u1"}`,
			&combinev1.UpdateIssueRequest{
				Title: proto.String("T"), Body: proto.String(""), Status: proto.String("closed"),
				Resolution: proto.String("done"), Labels: []string{"a", "b"}, AssigneeId: proto.String("u1"),
			},
		},
		{`{"status":"closed"}`, &combinev1.UpdateIssueRequest{Status: proto.String("closed")}},
		{`{"body":"Hi"}`, &combinev1.CreateCommentRequest{Body: "Hi"}},
		{
			`{"title":"T","body":"","source_branch":"f","target_branch":"main"}`,
			&combinev1.CreatePullRequestRequest{Title: "T", SourceBranch: "f", TargetBranch: "main"},
		},
		{
			`{"title":"T","body":"","status":"closed","assignee_id":"u1"}`,
			&combinev1.UpdatePullRequestRequest{
				Title: proto.String("T"), Body: proto.String(""), Status: proto.String("closed"), AssigneeId: proto.String("u1"),
			},
		},
		{`{"branch":"f","upstream_branch":"","dry_run":false}`, &combinev1.PublishBranchRequest{Branch: "f"}},
		{
			`{"branch":"f","upstream_branch":"g","dry_run":true,"force_with_lease":"` + sha + `"}`,
			&combinev1.PublishBranchRequest{Branch: "f", UpstreamBranch: "g", DryRun: true, ForceWithLease: &sha},
		},
		{
			`{"event":"APPROVE","body":"","head_sha":"h","on_behalf_of":"kaz"}`,
			&combinev1.ReviewUpstreamPullRequestRequest{Event: "APPROVE", HeadSha: "h", OnBehalfOf: "kaz"},
		},
		{
			`{"head_sha":"h","merge_method":"squash","commit_title":"","commit_message":"","delete_branch":true,"on_behalf_of":""}`,
			&combinev1.MergeUpstreamPullRequestRequest{HeadSha: "h", MergeMethod: "squash", DeleteBranch: true},
		},
		{`{"comment":"","on_behalf_of":"kaz"}`, &combinev1.CloseUpstreamPullRequestRequest{OnBehalfOf: "kaz"}},
	} {
		written, err := wire.Marshal(tc.want)
		if err != nil {
			t.Fatal(err)
		}
		withUnknown := strings.Replace(tc.plain, "{", `{"added_later":1,`, 1)
		for _, body := range []string{tc.plain, string(written), withUnknown} {
			got := tc.want.ProtoReflect().New().Interface()
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", strings.NewReader(body))
			if _, ok := readWireBody(w, r, got); !ok || !proto.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v (%s)", body, got, tc.want, w.Body)
			}
		}
	}
}

func TestIssueAndPullRequestBodies(t *testing.T) {
	st := openTestStore(t)
	router := newPolicyRouter(t, st, policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{}, log.Default())
	call := func(want int, method, path, body string) map[string]any {
		t.Helper()
		r := httptest.NewRequestWithContext(context.Background(), method, "/api/v1"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer root")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s %s = %d, want %d: %s", method, path, body, w.Code, want, w.Body)
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	expect := func(got map[string]any, title, body, status string) {
		t.Helper()
		gotBody, _ := got["body"].(string) // left out when empty
		if got["title"] != title || gotBody != body || got["status"] != status {
			t.Errorf("got %v, want title %q, body %q, status %q", got, title, body, status)
		}
	}
	labels := func(got map[string]any, want ...any) {
		t.Helper()
		if l, _ := got["labels"].([]any); !slices.Equal(l, want) {
			t.Errorf("labels = %v, want %v", got["labels"], want)
		}
	}
	call(201, "POST", "/repos", `{"name":"app"}`)

	const issue = "/repos/app/issues/1"
	created := call(201, "POST", "/repos/app/issues", `{"title":"T","body":"B","labels":["bug","ui"]}`)
	if created["number"] != "1" {
		t.Errorf("number = %#v, want the string 1", created["number"])
	}
	labels(created, "bug", "ui")
	call(400, "POST", "/repos/app/issues", `{"body":"B"}`)
	call(400, "POST", "/repos/app/issues", `{"title":7}`)
	call(400, "POST", "/repos/app/issues", ``)

	call(200, "PATCH", issue, `{}`)
	got := call(200, "GET", issue, "")
	expect(got, "T", "B", "open")
	labels(got, "bug", "ui")
	expect(call(200, "PATCH", issue, `{"title":"T2","body":null,"labels":null}`), "T2", "B", "open")
	call(200, "PATCH", issue, `{"body":""}`) // present, so it is changed
	call(200, "PATCH", issue, `{"status":"closed","resolution":"wontfix"}`)
	got = call(200, "GET", issue, "")
	expect(got, "T2", "", "closed")
	labels(got, "bug", "ui")
	call(200, "PATCH", issue, `{"labels":["x"]}`)
	labels(call(200, "GET", issue, ""), "x")
	call(200, "PATCH", issue, `{"labels":[]}`) // combine issues update --label ""
	labels(call(200, "GET", issue, ""))

	if c := call(201, "POST", issue+"/comments", `{"body":"Hi"}`); c["body"] != "Hi" {
		t.Errorf("comment = %v", c)
	}
	call(400, "POST", issue+"/comments", `{}`)

	const pull = "/repos/app/pulls/2" // numbered with the issues
	pr := call(201, "POST", "/repos/app/pulls", `{"title":"T","body":"B","sourceBranch":"f","target_branch":"main"}`)
	if pr["source_branch"] != "f" || pr["target_branch"] != "main" {
		t.Errorf("pull request = %v", pr)
	}
	call(400, "POST", "/repos/app/pulls", `{"title":"T","source_branch":"f"}`)
	expect(call(200, "PATCH", pull, `{}`), "T", "B", "open")
	expect(call(200, "PATCH", pull, `{"body":""}`), "T", "", "open")
	expect(call(200, "PATCH", pull, `{"title":"T2"}`), "T2", "", "open")
	expect(call(200, "PATCH", pull, `{"status":"closed"}`), "T2", "", "closed")

	const publish = "/repos/app/upstream/publish"
	if e := call(400, "POST", publish, `{}`)["error"].(string); !strings.Contains(e, "must not be empty") {
		t.Errorf("no branch: %s", e)
	}
	if e := call(400, "POST", publish, `{"branch":"f","upstream_branch":"a..b"}`)["error"].(string); !strings.Contains(e, `"a..b"`) {
		t.Errorf("bad upstream_branch: %s", e)
	}
}

// A body above the limit is refused without reading it all.
func TestReadWireBodyTooLarge(t *testing.T) {
	big := `{"body":"` + strings.Repeat("a", maxWireBody) + `"}`
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(big))
	w := httptest.NewRecorder()
	if _, ok := readWireBody(w, r, &combinev1.CreateCommentRequest{}); ok || w.Code != http.StatusBadRequest {
		t.Fatalf("ok = %v, status %d", ok, w.Code)
	}
}
