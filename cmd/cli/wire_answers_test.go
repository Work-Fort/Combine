package cli

import (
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
		{NewWhoamiCmd, "", &combinev1.CurrentUser{Subject: "s1", Username: "kaz", AuthMethod: "mtls"}, false, "Username: kaz Subject: s1 Auth method: mtls Super admin: false"},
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

// The other commands read the JSON that the server sends today, with 64-bit
// integers as numbers and empty fields present, and the wire form.
func TestCLIReadsPlainAnswers(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	const (
		repo = `{"name":"app","description":"","private":true,"mirror":false,"hidden":false,"allow_squash_merge":false,"allow_merge_commit":true,"allow_rebase_merge":false,"created_at":"2026-12-24T10:00:00Z"}`
		sync = `{"repo":"app","upstream_url":"u","dry_run":false,"branches":[{"ref":"refs/heads/main","action":"created","new_oid":"abc"}]}`
	)
	for _, tc := range []struct {
		cmd                func() *cobra.Command
		args, answer, want string
	}{
		{NewReposCmd, "list", "[" + repo + "]", "app true false"},
		{NewReposCmd, "list", "[]", "NAME PRIVATE HIDDEN DESCRIPTION"},
		{NewReposCmd, "get app", repo, "allow_squash_merge: false allow_merge_commit: true"},
		{NewReposCmd, "create app", repo, "created app (private=true)"},
		{NewReposCmd, "import app --upstream u", `{"repo":` + repo + `,"sync":` + sync + `}`, "imported app from u (1 branch(es), 0 tag(s))"},
		{NewReposCmd, "sync app", sync, "refs/heads/main created abc"},
		{NewReposCmd, "unpublish app f --expected-sha=abc", `{"upstream_branch":"f","upstream_url":"u","dry_run":false,"deleted":false,"already_gone":true}`, "upstream has no branch f (u)"},
		{
			NewReposCmd, "upstream app",
			`{"repo":"app","public_branches":["main"],"public_tags":[],"event_sources":[{"source":"ci","status":"ok","last_poll_at":"2026-12-24T10:00:00Z"},{"source":"pr","status":"new"}]}`,
			"events[ci]: ok at 2026-12-24T10:00:00Z events[pr]: new at never",
		},
		{
			NewReposCmd, "forge desired app", `{"repo":"app","revision":2,"settings":{"branch_rules":null},"created_by":"ops","created_at":"2026-12-24T10:00:00Z"}`,
			"revision 2 by ops at 2026-12-24T10:00:00Z branch_rules: null",
		},
		{
			NewReposCmd, "forge diff app",
			`{"repo":"app","desired_revision":2,"upstream":"u","entries":[{"path":"settings.topics","status":"differs","desired":["a"],"live":[]},{"path":"x","status":"missing","desired":1}],"drifted":2,"unknown":0,"last_report":{"checked_at":"2026-12-24T10:00:00Z","drifted":1}}`,
			`settings.topics differs ["a"] [] x missing 1 - app vs u (desired revision 2): 2 drifted, 0 unknown last drift report 2026-12-24T10:00:00Z: 1 drifted`,
		},
		{NewReposCmd, "forge history app", `{"revisions":[{"revision":2,"created_by":"ops","note":"n","created_at":"2026-12-24T10:00:00Z"}]}`, "2 2026-12-24T10:00:00Z ops n"},
		{NewPRsCmd, "commits app 7", `[{"sha":"0123456789abcdef","message":"Fix","author":"Al","date":"2026-12-24T10:00:00Z"}]`, "0123456789ab Al Fix"},
		{NewPRsCmd, "files app 7", `[{"filename":"a.go","additions":3,"deletions":0,"status":"added","is_binary":false}]`, "added +3 -0 a.go"},
		{NewReviewsCmd, "list app 7", `[{"id":5,"author":{"id":"u","username":"al"},"state":"approved","body":"","comments":[{"id":1,"line":2}]}]`, "5 approved al 1"},
		{NewReviewsCmd, "submit app 7 --state approved", `{"id":"5","state":"approved"}`, "submitted approved review #5 on PR #7"},
		{NewCICmd, "rerun app --run 9", `{"repo":"app","run_id":90000000001,"head_sha":"abc","reruns":1,"max_reruns":2}`, "run 90000000001 (commit abc, re-run 1 of 2)"},
		{NewCICmd, "cancel app --run 9 --force", `{"repo":"app","run_id":"9","force":true}`, "force-cancelling run 9"},
		{NewCICmd, "dispatch app check.yml", `{"repo":"app","workflow":"check.yml","ref":"main","run_id":77,"html_url":"u"}`, "started check.yml on main: run 77 u"},
		{NewCICmd, "dispatch app check.yml", `{"repo":"app","workflow":"check.yml","ref":"main","note":"n"}`, "started check.yml on main: n"},
		{
			NewBundlesCmd, "cleanup", `{"dry_run":false,"freed_bytes":2048,"removed":[{"project_id":"p","app_id":"a","digest":"d","uploaded_at":"2026-12-24T10:00:00Z","freed_bytes":2048}]}`,
			"p a d 2026-12-24T10:00:00Z 2.0 KiB Removed 1 web bundles, freeing 2.0 KiB.",
		},
		{
			NewWhoamiCmd, "", `{"subject":"s1","username":"kaz","type":"user","auth_method":"oidc","super_admin":false,"policy_admin":true,"teams":["core","ops"],"super_admin_note":"n"}`,
			"Username: kaz Subject: s1 Auth method: oidc Super admin: false Note: n Teams: core, ops",
		},
		{NewWhoamiCmd, "", `{"subject":"s1","username":"kaz","auth_method":"mtls","super_admin":true,"policy_admin":true,"teams":[]}`, "Super admin: true"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.answer)) }))
		out, err := runCLICmd(t, tc.cmd(), "", append(strings.Fields(tc.args), "--server-url", srv.URL)...)
		srv.Close()
		if got := strings.Join(strings.Fields(out), " "); err != nil || !strings.Contains(got, tc.want) {
			t.Errorf("%s = %q (%v), want %q", tc.args, got, err, tc.want)
		}
	}
}
