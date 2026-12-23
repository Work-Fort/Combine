package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
)

// The commands read the Proto form of the repository API's answers: 64-bit
// integers are strings and empty fields are left out.
func TestCLIReadsWireAnswers(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	author := &combinev1.UserRef{Id: "u1", Username: "alice"}
	issue := &combinev1.Issue{Number: 3, Title: "Bug", Status: "open", Author: author}
	pull := &combinev1.PullRequest{Number: 7, Title: "Feat", Status: "open", SourceBranch: "f", TargetBranch: "main", Author: author, Mergeable: proto.Bool(false)}
	upstream := &combinev1.UpstreamPullRequest{Number: 9, Title: "Bump", State: "open", SourceBranch: "d", TargetBranch: "main"}
	comment := &combinev1.IssueComment{Id: 12, Author: author, Body: "Hi"}

	for _, tc := range []struct {
		cmd    func() *cobra.Command
		args   string
		answer proto.Message
		list   bool
		want   string
	}{
		{NewIssuesCmd, "list app", issue, true, "#3 open alice Bug"},
		{NewIssuesCmd, "get app 3", issue, false, "#3 Bug status: open author: alice"},
		{NewIssuesCmd, "create app --title Bug", issue, false, "created issue #3: Bug"},
		{NewIssuesCmd, "update app 3 --status open", issue, false, "updated issue #3 (status=open)"},
		{NewIssuesCmd, "comments app 3", comment, true, "12 alice Hi"},
		{NewIssuesCmd, "comment app 3 --body Hi", comment, false, "12"},
		{NewPRsCmd, "list app", pull, true, "#7 open f -> main alice Feat"},
		{NewPRsCmd, "get app 7", pull, false, "mergeable: false"},
		{NewPRsCmd, "create app --title Feat --source f", pull, false, "created PR #7 (f -> main): Feat"},
		{NewPRsCmd, "update app 7 --status open", pull, false, "updated PR #7 (status=open)"},
		{NewPRsCmd, "merge app 7", pull, false, "merged PR #7 via merge"},
		{
			NewReposCmd, "publish app f", &combinev1.PublishBranchResponse{Branch: "f", UpstreamBranch: "f", Commit: "abc", UpstreamUrl: "u", Pushed: true}, false,
			"published f:abc -> f (u)",
		},
		{
			NewCICmd, "checks app --pr 7", &combinev1.ListCiChecksResponse{
				Upstream: "acme/app", Sha: "abc", Summary: &combinev1.CiCheckSummary{Total: 2, Passed: 2},
				Checks: []*combinev1.CiCheck{{Name: "lint", State: "success", RunId: 90000000001, JobId: 5}, {Name: "ext", State: "success"}},
			}, false, "lint success 90000000001 5 ext success - - acme/app @ abc: 2 checks, 2 passed, 0 failed, 0 pending, 0 other",
		},
		{NewCICmd, "checks app --pr 7", &combinev1.ListCiChecksResponse{Upstream: "acme/app", Sha: "abc", Summary: &combinev1.CiCheckSummary{}}, false, "0 checks"},
		{NewCICmd, "logs app --job 5 --json", &combinev1.CiJobLog{Job: &combinev1.CiJob{Id: 5}, Log: "x"}, false, `"id": "5"`},
		{NewUpstreamCmd, "prs list app", &combinev1.ListUpstreamPullRequestsResponse{PullRequests: []*combinev1.UpstreamPullRequest{upstream}}, false, "#9 open d -> main"},
		{NewUpstreamCmd, "prs get app 9", upstream, false, "#9 Bump State: open"},
		{NewUpstreamCmd, "prs close app 9", &combinev1.UpstreamPullRequest{Number: 9, State: "closed", Url: "u"}, false, "#9 closed: u"},
		{NewUpstreamCmd, "prs review app 9 --event approve", &combinev1.ReviewUpstreamPullRequestResponse{Id: 80, State: "APPROVED"}, false, "review 80 on #9: APPROVED"},
		{
			NewUpstreamCmd, "prs merge app 9 --head-sha abc",
			&combinev1.MergeUpstreamPullRequestResponse{Sha: "def", Merged: true, Upstream: "acme/app", Number: 9, TargetBranch: "main", LocalPullRequestsMerged: []int64{4, 6}}, false,
			"acme/app #9 merged into main as def marked local pull request #4 merged marked local pull request #6 merged",
		},
	} {
		body, err := wire.Marshal(tc.answer)
		if err != nil {
			t.Fatal(err)
		}
		if tc.list {
			body = []byte("[" + string(body) + "]")
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
		out, err := runCLICmd(t, tc.cmd(), "", append(strings.Fields(tc.args), "--server-url", srv.URL)...)
		srv.Close()
		if got := strings.Join(strings.Fields(out), " "); err != nil || !strings.Contains(got, tc.want) {
			t.Errorf("%s = %q (%v), want %q", tc.args, got, err, tc.want)
		}
	}
}

func TestWireInt(t *testing.T) {
	for in, want := range map[string]wireInt{`7`: 7, `"7"`: 7, `"9007199254740993"`: 9007199254740993, `null`: 0} {
		var n wireInt
		if err := json.Unmarshal([]byte(in), &n); err != nil || n != want {
			t.Errorf("%s = %d (%v), want %d", in, n, err, want)
		}
	}
	for _, in := range []string{`""`, `"x"`, `1.5`, `true`, `{}`} {
		if err := json.Unmarshal([]byte(in), new(wireInt)); err == nil {
			t.Errorf("%s was accepted", in)
		}
	}
}
