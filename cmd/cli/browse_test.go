package cli

import (
	"net/http"
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/spf13/cobra"
)

func TestCrossRepoPRsAndBrowseCLI(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	srv := newWireServer(t)
	author := &combinev1.UserRef{Username: "alice"}
	pull := "[" + wireText(t, &combinev1.PullRequest{
		Repo: "org/app", Number: 7, Title: "Feat", Status: "open", SourceBranch: "f", TargetBranch: "main", Author: author, ReviewState: "approved",
	}) + "]"
	commit := &combinev1.RepoCommit{Sha: sha, Message: "Fix it\n\nBecause.", Author: "Al", AuthorEmail: "al@example.com"}
	diff := &combinev1.RepoDiff{TotalFiles: 3, Files: []*combinev1.DiffFile{
		{Path: "b.go", OldPath: "a.go", Status: "renamed", Additions: 1, Deletions: 1, Hunks: []*combinev1.DiffHunk{{
			Header: "@@ -1,2 +1,2 @@", Lines: []*combinev1.DiffLine{{Type: "context", Content: "same"}, {Type: "del", Content: "old"}, {Type: "add", Content: "new"}},
		}}},
		{Path: "big.txt", Status: "modified", Additions: 9000, IsTruncated: true},
	}}
	commits := wireText(t, &combinev1.ListRepoCommitsResponse{Ref: "main", Page: 2, Limit: 1, HasMore: true, Commits: []*combinev1.RepoCommit{commit}})
	paths := wireText(t, &combinev1.ListRepoPathsResponse{Ref: "main", CommitSha: sha, Paths: []string{"README.md", "docs/a b.md"}, Truncated: true})
	oneCommit := wireText(t, &combinev1.GetRepoCommitResponse{Commit: commit, Diff: diff})
	compare := wireText(t, &combinev1.CompareRefsResponse{
		BaseRef: "main", HeadRef: "feat/x", Mode: "three_dot", BaseSha: "aaa", HeadSha: sha, TotalCommits: 300, Commits: []*combinev1.RepoCommit{commit}, Diff: diff,
	})

	for _, tc := range []struct {
		cmd               func() *cobra.Command
		args, answer      string
		path, query, want string
		not               string
	}{
		{cmd: NewPRsCmd, args: "list", answer: pull, path: "/api/v1/pulls", want: "org/app #7 open f -> main alice approved - Feat", not: "more pull requests"},
		{
			cmd: NewPRsCmd, args: "list --status all --repo org/app --query fix --page 2 --limit 1", answer: pull,
			path: "/api/v1/pulls", query: "limit=1&page=2&q=fix&repo=org%2Fapp&status=all", want: "there may be more pull requests: --page 3",
		},
		{cmd: NewPRsCmd, args: "list", answer: "[]", path: "/api/v1/pulls", want: "REPO NUMBER STATUS"},
		{
			cmd: NewPRsCmd, args: "list org/app", answer: pull, path: "/api/v1/repos/org/app/pulls",
			want: "NUMBER STATUS HEAD -> BASE AUTHOR TITLE #7 open f -> main alice Feat", not: "REPO",
		},
		{cmd: NewPRsCmd, args: "list org/app --status merged", answer: "[]", path: "/api/v1/repos/org/app/pulls", query: "status=merged", want: "NUMBER STATUS"},
		{cmd: NewReposCmd, args: "commits org/app", answer: commits, path: "/api/v1/repos/org/app/commits", want: "0123456789ab - Al Fix it more commits: --page 3"},
		{
			cmd: NewReposCmd, args: "commits org/app --ref feat/x --page 2 --limit 1", answer: commits,
			path: "/api/v1/repos/org/app/commits", query: "limit=1&page=2&ref=feat%2Fx", want: "Fix it",
		},
		{
			cmd: NewReposCmd, args: "commits org/app --path docs/a.md --limit 1", answer: commits,
			path: "/api/v1/repos/org/app/commits", query: "limit=1&path=docs%2Fa.md", want: "Fix it",
		},
		{cmd: NewReposCmd, args: "paths org/app", answer: paths, path: "/api/v1/repos/org/app/paths", want: "README.md docs/a b.md only the first 2 files are listed"},
		{
			cmd: NewReposCmd, args: "paths org/app --ref feat/x --query A&b --limit 2", answer: `{"ref":"feat/x","paths":["a&b"]}`,
			path: "/api/v1/repos/org/app/paths", query: "limit=2&q=A%26b&ref=feat%2Fx", want: "a&b", not: "only the first",
		},
		{
			cmd: NewReposCmd, args: "commit org/app " + sha, answer: oneCommit, path: "/api/v1/repos/org/app/commits/" + sha,
			want: "commit " + sha + " author: Al <al@example.com> date: - Fix it Because. STATUS ADD DEL FILE renamed +1 -1 a.go -> b.go " +
				"modified +9000 -0 big.txt only 2 of 3 changed files are listed", not: "@@",
		},
		{
			cmd: NewReposCmd, args: "commit org/app " + sha + " --path b.go --full", answer: oneCommit,
			path: "/api/v1/repos/org/app/commits/" + sha, query: "full=true&path=b.go", want: "@@ -1,2 +1,2 @@ same -old +new big.txt: the diff is too large",
		},
		{
			cmd: NewReposCmd, args: "compare org/app --head feat/x", answer: compare, path: "/api/v1/repos/org/app/compare", query: "head=feat%2Fx&mode=three_dot",
			want: "main (aaa) -> feat/x (0123456789ab), three_dot: 300 commit(s) SHA DATE AUTHOR MESSAGE 0123456789ab - Al Fix it only the newest 1 commits are listed STATUS",
		},
		{
			cmd: NewReposCmd, args: "compare org/app --head feat/x --base v1 --mode two_dot --path b.go --full", answer: compare,
			path: "/api/v1/repos/org/app/compare", query: "base=v1&full=true&head=feat%2Fx&mode=two_dot&path=b.go", want: "-old +new",
		},
	} {
		t.Run(tc.args, func(t *testing.T) {
			srv.status, srv.body = http.StatusOK, tc.answer
			calls, out, errOut, err := srv.run(t, tc.cmd(), strings.Fields(tc.args)...)
			got := squeeze(out + errOut)
			if err != nil || !strings.Contains(got, tc.want) || (tc.not != "" && strings.Contains(got, tc.not)) {
				t.Errorf("output = %q (%v), want %q and not %q", got, err, tc.want, tc.not)
			}
			if len(calls) != 1 || calls[0].method != http.MethodGet || calls[0].path != tc.path || calls[0].query != tc.query {
				t.Errorf("calls = %+v, want %s?%s", calls, tc.path, tc.query)
			}
			_, out, errOut, err = srv.run(t, tc.cmd(), append(strings.Fields(tc.args), "--json")...)
			var want strings.Builder
			if werr := writeJSONBytes(&want, []byte(tc.answer)); werr != nil || err != nil || out != want.String() || errOut != "" {
				t.Errorf("--json = %q %q (%v), want %q", out, errOut, err, want.String())
			}
		})
	}

	// Refused before anything is sent.
	for _, tc := range []struct {
		cmd        func() *cobra.Command
		args, want string
	}{
		{NewPRsCmd, "list org/app --query x", "--query can't be used with <repo>"},
		{NewPRsCmd, "list --page 0", "--page must be a positive integer"},
		{NewReposCmd, "paths org/app --limit 0", "--limit must be a positive integer"},
		{NewReposCmd, "commits org/app --limit 0", "--limit must be a positive integer"},
		{NewReposCmd, "commit org/app abc --full", "--full needs --path"},
		{NewReposCmd, "compare org/app", `"head" not set`},
		{NewReposCmd, "compare org/app --head x --mode dots", "invalid --mode"},
	} {
		if calls, _, _, err := srv.run(t, tc.cmd(), strings.Fields(tc.args)...); err == nil || !strings.Contains(err.Error(), tc.want) || len(calls) != 0 {
			t.Errorf("%s: %d calls, error %v, want %q", tc.args, len(calls), err, tc.want)
		}
	}

	srv.status, srv.body = http.StatusNotFound, `{"code":"ref_not_found","error":"head not found"}`
	if _, _, _, err := srv.run(t, NewReposCmd(), "compare", "org/app", "--head", "gone"); err == nil || err.Error() != "API 404: head not found" {
		t.Errorf("a missing ref = %v", err)
	}
}
