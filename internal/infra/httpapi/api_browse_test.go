package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/tests/testports"
)

type browseAPI struct {
	t       *testing.T
	router  http.Handler
	repoDir string
	work    string
	f       *fake.Forge
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Tester", "GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester", "GIT_COMMITTER_EMAIL=tester@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeWorkFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lines(n int, prefix string) string {
	var sb strings.Builder
	for i := 1; i <= n; i++ {
		sb.WriteString(prefix + strings.Repeat("-", i) + "\n")
	}
	return sb.String()
}

// newBrowseAPI sets up org/app and org/other; ops reads org/app only, bot
// reads and writes both, boss has nothing.
func newBrowseAPI(t *testing.T) *browseAPI {
	t.Helper()
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	f := fake.New()
	f.Put(ref, forgetest.FixtureSettings(), forgetest.FixtureRules())
	for _, pr := range forgetest.FixturePRs(ref) {
		f.PutPR(ref, pr)
	}
	f.PutPRFiles(ref, forgetest.PROpen, forgetest.FixturePRFiles())
	a := &browseAPI{t: t, repoDir: t.TempDir(), f: f}
	a.router = newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.Repos(a.repoDir)}, log.New(&strings.Builder{}))
	a.expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read", "repo:write", "pr:read", "pr:write", "pr:merge"]},
		{"repo": "org/app", "principals": ["ops"], "capabilities": ["repo:read", "pr:read"]},
	]}`, "")
	for _, name := range []string{"org/app", "org/other"} {
		a.expect(201, "root", "POST", "/repos", `{"name":"`+name+`"}`, "")
	}
	return a
}

func (a *browseAPI) do(user, method, path, body string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, "/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+user)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	a.router.ServeHTTP(w, req)
	return w
}

func (a *browseAPI) expect(want int, user, method, path, body, contains string) string {
	a.t.Helper()
	w := a.do(user, method, path, body)
	if w.Code != want || !strings.Contains(w.Body.String(), contains) {
		a.t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, w.Code, want, contains, w.Body.String())
	}
	return w.Body.String()
}

func (a *browseAPI) getJSON(user, path string, out any) {
	a.t.Helper()
	body := a.expect(200, user, "GET", path, "", "")
	if err := json.Unmarshal([]byte(body), out); err != nil {
		a.t.Fatalf("decode %s: %v: %s", path, err, body)
	}
}

func (a *browseAPI) bare(name string) string { return filepath.Join(a.repoDir, name+".git") }

// seed pushes main (c1: README.md, lines.txt, logo.bin; tag v1) and feat
// (c2: changes line 15 of lines.txt, adds new.txt) to org/app.
func (a *browseAPI) seed() (c1, c2 string) {
	t := a.t
	t.Helper()
	a.work = filepath.Join(t.TempDir(), "work")
	runGit(t, filepath.Dir(a.work), "init", "-q", "-b", "main", a.work)
	writeWorkFile(t, a.work, "README.md", "hello\n")
	writeWorkFile(t, a.work, "lines.txt", lines(30, "l"))
	writeWorkFile(t, a.work, "logo.bin", "\x00\x01\x02")
	runGit(t, a.work, "add", "-A")
	runGit(t, a.work, "commit", "-q", "-m", "initial")
	runGit(t, a.work, "tag", "v1")
	c1 = runGit(t, a.work, "rev-parse", "HEAD")
	runGit(t, a.work, "checkout", "-q", "-b", "feat")
	writeWorkFile(t, a.work, "lines.txt", strings.Replace(lines(30, "l"), "l"+strings.Repeat("-", 15)+"\n", "fifteen\n", 1))
	writeWorkFile(t, a.work, "new.txt", "new\n")
	runGit(t, a.work, "add", "-A")
	runGit(t, a.work, "commit", "-q", "-m", "feature")
	c2 = runGit(t, a.work, "rev-parse", "HEAD")
	bare := a.bare("org/app")
	runGit(t, a.work, "push", "-q", bare, "main", "feat", "v1")
	runGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return c1, c2
}

func TestBrowseAPI(t *testing.T) {
	a := newBrowseAPI(t)
	c1, c2 := a.seed()

	// Auth: repo:read.
	a.expect(403, "boss", "GET", "/repos/org/app/branches", "", "forbidden")
	a.expect(404, "bot", "GET", "/repos/org/none/branches", "", "not_found")

	var repo map[string]any
	a.getJSON("ops", "/repos/org/app", &repo)
	if repo["default_branch"] != "main" {
		t.Errorf("default_branch = %v", repo["default_branch"])
	}
	var repos []map[string]any
	a.getJSON("ops", "/repos", &repos)
	if len(repos) != 1 || repos[0]["default_branch"] != "main" {
		t.Errorf("repos = %v", repos)
	}

	var branches []branchResponse
	a.getJSON("ops", "/repos/org/app/branches", &branches)
	if len(branches) != 2 || branches[0] != (branchResponse{Name: "feat", SHA: c2}) || branches[1] != (branchResponse{Name: "main", SHA: c1, IsDefault: true}) {
		t.Errorf("branches = %+v", branches)
	}
	var tags []tagResponse
	a.getJSON("ops", "/repos/org/app/tags", &tags)
	if len(tags) != 1 || tags[0] != (tagResponse{Name: "v1", SHA: c1}) {
		t.Errorf("tags = %+v", tags)
	}

	var commits commitListResponse
	a.getJSON("ops", "/repos/org/app/commits", &commits)
	if commits.Ref != "main" || len(commits.Commits) != 1 || commits.Commits[0].SHA != c1 || commits.HasMore {
		t.Errorf("commits = %+v", commits)
	}
	a.getJSON("ops", "/repos/org/app/commits?ref=feat&limit=1", &commits)
	if len(commits.Commits) != 1 || commits.Commits[0].SHA != c2 || !commits.HasMore || commits.Commits[0].Parents[0] != c1 {
		t.Errorf("feat commits = %+v", commits)
	}
	a.getJSON("ops", "/repos/org/app/commits?ref=feat&limit=1&page=2", &commits)
	if len(commits.Commits) != 1 || commits.Commits[0].SHA != c1 || commits.HasMore {
		t.Errorf("feat page 2 = %+v", commits)
	}
	a.expect(404, "ops", "GET", "/repos/org/app/commits?ref=nope", "", "ref_not_found")
	a.expect(400, "ops", "GET", "/repos/org/app/commits?limit=0", "", "invalid_request")

	// A root commit diffs against the empty tree.
	var root commitDetailResponse
	a.getJSON("ops", "/repos/org/app/commits/"+c1, &root)
	if root.Commit.SHA != c1 || root.Diff.TotalFiles != 3 || root.Diff.HeadSHA != c1 || root.Diff.BaseSHA == "" {
		t.Errorf("root commit = %+v", root)
	}
	for _, f := range root.Diff.Files {
		if f.Status != domain.DiffStatusAdded || (f.Path == "logo.bin") != f.IsBinary {
			t.Errorf("root file = %+v", f)
		}
	}
	var detail commitDetailResponse
	a.getJSON("ops", "/repos/org/app/commits/feat?path=lines.txt&full=true", &detail)
	if detail.Commit.SHA != c2 || detail.Diff.BaseSHA != c1 || len(detail.Diff.Files) != 1 || detail.Diff.Files[0].Additions != 1 {
		t.Errorf("commit = %+v", detail)
	}
	a.expect(400, "ops", "GET", "/repos/org/app/commits/feat?full=true", "", "needs path")
	a.expect(400, "ops", "GET", "/repos/org/app/commits/feat?path=../x", "", "invalid path")
	a.expect(404, "ops", "GET", "/repos/org/app/commits/"+strings.Repeat("ab", 20), "", "ref_not_found")

	// Compare: base defaults to the default branch, mode to three_dot.
	var cmp compareResponse
	a.getJSON("ops", "/repos/org/app/compare?head=feat", &cmp)
	if cmp.BaseRef != "main" || cmp.Mode != "three_dot" || cmp.BaseSHA != c1 || cmp.HeadSHA != c2 || cmp.MergeBaseSHA != c1 ||
		cmp.TotalCommits != 1 || len(cmp.Commits) != 1 || cmp.Diff.TotalFiles != 2 || cmp.Diff.MergeBaseSHA != c1 {
		t.Errorf("compare = %+v", cmp)
	}
	cmp = compareResponse{}
	a.getJSON("ops", "/repos/org/app/compare?base=feat&head=main&mode=two_dot", &cmp)
	if cmp.Mode != "two_dot" || cmp.TotalCommits != 0 || cmp.Diff.TotalFiles != 2 || cmp.Diff.MergeBaseSHA != "" {
		t.Errorf("two-dot compare = %+v", cmp)
	}
	a.expect(400, "ops", "GET", "/repos/org/app/compare", "", "head is required")
	a.expect(400, "ops", "GET", "/repos/org/app/compare?head=feat&mode=x", "", "mode must be")
	a.expect(404, "ops", "GET", "/repos/org/app/compare?head=nope", "", "head not found")

	// Line windows.
	var bl blobLinesResponse
	a.getJSON("ops", "/repos/org/app/blobs/lines?ref=feat&path=lines.txt&start=14&end=16", &bl)
	if bl.ResolvedSHA != c2 || bl.TotalLines != 30 || bl.EOF || len(bl.Lines) != 3 || bl.Lines[1].Line != 15 || bl.Lines[1].Content != "fifteen" {
		t.Errorf("lines = %+v", bl)
	}
	a.getJSON("ops", "/repos/org/app/blobs/lines?path=lines.txt&start=28&end=900", &bl)
	if bl.Ref != "main" || !bl.EOF || len(bl.Lines) != 3 || bl.Lines[2].Line != 30 {
		t.Errorf("lines to the end = %+v", bl)
	}
	a.getJSON("ops", "/repos/org/app/blobs/lines?path=logo.bin", &bl)
	if !bl.IsBinary || len(bl.Lines) != 0 || !bl.EOF {
		t.Errorf("binary = %+v", bl)
	}
	a.getJSON("ops", "/repos/org/app/blobs/lines?path=lines.txt&start=1&end=100000", &bl)
	if len(bl.Lines) != 30 {
		t.Errorf("clamped = %d lines", len(bl.Lines))
	}
	for _, p := range []string{"", "../etc/passwd", "/abs", "a//b", "./x"} {
		a.expect(400, "ops", "GET", "/repos/org/app/blobs/lines?path="+p, "", "invalid_request")
	}
	a.expect(400, "ops", "GET", "/repos/org/app/blobs/lines?path=lines.txt&start=5&end=2", "", "end must not")
	a.expect(404, "ops", "GET", "/repos/org/app/blobs/lines?path=missing.txt", "", "path_not_found")
	a.expect(403, "boss", "GET", "/repos/org/app/blobs/lines?path=lines.txt", "", "forbidden")
}

func TestListCommitsFilteredByPath(t *testing.T) {
	a := newBrowseAPI(t)
	c1, c2 := a.seed()
	if err := os.Mkdir(filepath.Join(a.work, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	commit := func(name, content string) string {
		writeWorkFile(t, a.work, name, content)
		runGit(t, a.work, "add", "-A")
		runGit(t, a.work, "commit", "-q", "-m", name)
		return runGit(t, a.work, "rev-parse", "HEAD")
	}
	d1 := commit("docs/a.md", "a\n")
	d2 := commit("docs/b.md", "b\n")
	star := commit("*.txt", "a name that is also a pattern\n")
	commit("last.md", "last\n")
	runGit(t, a.work, "push", "-q", a.bare("org/app"), "feat")

	for _, tc := range []struct {
		query string
		more  bool
		want  []string
	}{
		{"path=lines.txt", false, []string{c2, c1}},
		{"path=lines.txt&limit=1", true, []string{c2}},
		{"path=lines.txt&limit=1&page=2", false, []string{c1}},
		{"path=lines.txt&limit=1&page=3", false, nil},
		{"path=README.md&limit=1", false, []string{c1}},
		{"path=docs", false, []string{d2, d1}},
		{"path=docs/", false, []string{d2, d1}},
		{"path=docs/a.md", false, []string{d1}},
		{"path=*.txt", false, []string{star}},
		{"path=:(exclude)docs", false, nil},
		{"path=nope", false, nil},
	} {
		var got commitListResponse
		a.getJSON("ops", "/repos/org/app/commits?ref=feat&"+tc.query, &got)
		var shas []string
		for _, c := range got.Commits {
			shas = append(shas, c.SHA)
		}
		if !slices.Equal(shas, tc.want) || got.HasMore != tc.more || got.Ref != "feat" {
			t.Errorf("%s = %v, more %v, ref %q; want %v, more %v", tc.query, shas, got.HasMore, got.Ref, tc.want, tc.more)
		}
	}
	// The ref counts too: main doesn't have the change of feat.
	var main commitListResponse
	a.getJSON("ops", "/repos/org/app/commits?ref=main&path=lines.txt", &main)
	if len(main.Commits) != 1 || main.Commits[0].SHA != c1 {
		t.Errorf("main = %+v", main)
	}
	for _, path := range []string{"/", "/etc/passwd", "../x", "docs/../README.md", "docs/..", "./docs", "docs//a.md", "docs//", "a%00b", "a%0Ab", "a%1Bb", "a%7Fb", "%zz"} {
		a.expect(400, "ops", "GET", "/repos/org/app/commits?ref=feat&path="+path, "", "invalid_request")
	}
	a.expect(403, "boss", "GET", "/repos/org/app/commits?path=lines.txt", "", "forbidden")
}

func TestListRepoPathsWholeRepoSearch(t *testing.T) {
	a := newBrowseAPI(t)

	// An empty repository has no files, and no commit that a ref could name.
	if body := a.expect(200, "bot", "GET", "/repos/org/other/paths", "", ""); !strings.Contains(body, `"paths":[]`) || !strings.Contains(body, `"truncated":false`) {
		t.Errorf("empty repository = %s", body)
	}
	a.expect(404, "bot", "GET", "/repos/org/other/paths?ref=main", "", "ref_not_found")

	c1, c2 := a.seed()
	for _, name := range []string{"src/deep/er/Find Me.GO", "src/deep/tab\tline\n\"é\".txt", "src/main.go", "Ünï/x.md"} {
		if err := os.MkdirAll(filepath.Join(a.work, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeWorkFile(t, a.work, name, "x\n")
	}
	runGit(t, a.work, "add", "-A")
	// A submodule isn't a file.
	runGit(t, a.work, "update-index", "--add", "--cacheinfo", "160000,"+c1+",src/module")
	runGit(t, a.work, "commit", "-q", "-m", "nested")
	c3 := runGit(t, a.work, "rev-parse", "HEAD")
	runGit(t, a.work, "push", "-q", a.bare("org/app"), "feat")

	odd := "src/deep/tab\tline\n\"é\".txt"
	all := []string{"README.md", "lines.txt", "logo.bin", "new.txt", "src/deep/er/Find Me.GO", odd, "src/main.go", "Ünï/x.md"}
	for _, tc := range []struct {
		query, ref, sha string
		truncated       bool
		want            []string
	}{
		{"", "main", c1, false, []string{"README.md", "lines.txt", "logo.bin"}},
		{"?ref=v1&q=LOGO", "v1", c1, false, []string{"logo.bin"}},
		{"?ref=" + c2, c2, c2, false, []string{"README.md", "lines.txt", "logo.bin", "new.txt"}},
		{"?ref=feat", "feat", c3, false, all},
		{"?ref=feat&limit=100000", "feat", c3, false, all},
		{"?ref=feat&q=find+me.go", "feat", c3, false, []string{"src/deep/er/Find Me.GO"}},
		{"?ref=feat&q=DEEP/", "feat", c3, false, []string{"src/deep/er/Find Me.GO", odd}},
		{"?ref=feat&q=%C3%BCn%C3%8F", "feat", c3, false, []string{"Ünï/x.md"}},
		{"?ref=feat&q=*.go", "feat", c3, false, []string{}},
		{"?ref=feat&q=module", "feat", c3, false, []string{}},
		{"?ref=feat&limit=2", "feat", c3, true, all[:2]},
		{"?ref=feat&q=.go&limit=1", "feat", c3, true, []string{"src/deep/er/Find Me.GO"}},
		{"?ref=feat&q=.go&limit=2", "feat", c3, false, []string{"src/deep/er/Find Me.GO", "src/main.go"}},
	} {
		var got combinev1.ListRepoPathsResponse
		if err := wire.Unmarshal([]byte(a.expect(200, "ops", "GET", "/repos/org/app/paths"+tc.query, "", "")), &got); err != nil {
			t.Fatal(err)
		}
		if got.Ref != tc.ref || got.CommitSha != tc.sha || got.Truncated != tc.truncated || !slices.Equal(got.Paths, tc.want) {
			t.Errorf("%q = %v; want ref %s at %s, truncated %v, %q", tc.query, &got, tc.ref, tc.sha, tc.truncated, tc.want)
		}
	}

	a.expect(403, "boss", "GET", "/repos/org/app/paths", "", "forbidden")
	a.expect(403, "ops", "GET", "/repos/org/other/paths", "", "forbidden")
	a.expect(404, "bot", "GET", "/repos/org/none/paths", "", "not_found")
	a.expect(404, "ops", "GET", "/repos/org/app/paths?ref=nope", "", "ref_not_found")
	for _, query := range []string{"limit=0", "limit=x", "q=%zz"} {
		a.expect(400, "ops", "GET", "/repos/org/app/paths?"+query, "", "invalid_request")
	}
}

func TestPullRequestDiffAPI(t *testing.T) {
	a := newBrowseAPI(t)
	c1, c2 := a.seed()

	a.expect(201, "bot", "POST", "/repos/org/app/pulls", `{"title":"Feat","source_branch":"feat","target_branch":"main"}`, "")
	var pr combinev1.PullRequest
	getPR := func() {
		t.Helper()
		body := a.expect(200, "ops", "GET", "/repos/org/app/pulls/1", "", "")
		if err := wire.Unmarshal([]byte(body), &pr); err != nil {
			t.Fatal(err)
		}
	}
	getPR()
	if pr.BaseSha != c1 || pr.HeadSha != c2 || pr.MergeBaseSha != c1 {
		t.Errorf("open PR = %v", &pr)
	}

	// Plain text stays the default.
	if w := a.do("ops", "GET", "/repos/org/app/pulls/1/diff", ""); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") ||
		!strings.Contains(w.Body.String(), "diff --git") {
		t.Errorf("text diff = %d %s", w.Code, w.Body.String())
	}
	var d domain.StructuredDiff
	a.getJSON("ops", "/repos/org/app/pulls/1/diff?format=json", &d)
	if d.BaseSHA != c1 || d.HeadSHA != c2 || d.MergeBaseSHA != c1 || d.TotalFiles != 2 || d.Truncated {
		t.Errorf("json diff = %+v", d)
	}
	w := a.do("ops", "GET", "/repos/org/app/pulls/1/diff?path=lines.txt&full=true", "", "Accept", "application/json")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"content":"fifteen"`) || !strings.Contains(w.Body.String(), `"total_files":1`) {
		t.Errorf("negotiated diff = %d %s", w.Code, w.Body.String())
	}
	if w := a.do("ops", "GET", "/repos/org/app/pulls/1/diff", "", "Accept", "text/plain, application/json;q=0.5"); strings.HasPrefix(w.Body.String(), "{") {
		t.Errorf("text preferred but got JSON: %s", w.Body.String())
	}

	var files []changedFileResponse
	a.getJSON("ops", "/repos/org/app/pulls/1/files", &files)
	if len(files) != 2 || files[0].Filename != "lines.txt" || files[0].Status != "modified" || files[0].Additions != 1 || files[1].Filename != "new.txt" ||
		files[1].Status != "added" {
		t.Errorf("files = %+v", files)
	}

	// Merging persists the commits, so the diff outlives the branch.
	a.expect(200, "bot", "POST", "/repos/org/app/pulls/1/merge", `{"merge_method":"merge"}`, `"status":"merged"`)
	runGit(t, a.bare("org/app"), "update-ref", "-d", "refs/heads/feat")
	getPR()
	if pr.BaseSha != c1 || pr.HeadSha != c2 || pr.MergeBaseSha != c1 {
		t.Errorf("merged PR = %v", &pr)
	}
	a.getJSON("ops", "/repos/org/app/pulls/1/diff?format=json", &d)
	if d.TotalFiles != 2 || d.HeadSHA != c2 {
		t.Errorf("merged diff = %+v", d)
	}
	a.getJSON("ops", "/repos/org/app/pulls/1/files", &files)
	if len(files) != 2 {
		t.Errorf("merged files = %+v", files)
	}

	// Closing persists them too; reopening goes back to the branches.
	runGit(t, a.work, "push", "-q", a.bare("org/app"), "feat:feat2")
	a.expect(201, "bot", "POST", "/repos/org/app/pulls", `{"title":"Again","source_branch":"feat2","target_branch":"main"}`, "")
	a.expect(200, "bot", "PATCH", "/repos/org/app/pulls/2", `{"status":"closed"}`, `"head_sha":"`+c2+`"`)
	runGit(t, a.bare("org/app"), "update-ref", "-d", "refs/heads/feat2")
	a.getJSON("ops", "/repos/org/app/pulls/2/diff?format=json", &d)
	if d.HeadSHA != c2 || d.TotalFiles != 0 {
		// main now contains feat, so nothing is left to show.
		t.Errorf("closed diff = %+v", d)
	}
	a.expect(404, "ops", "GET", "/repos/org/app/pulls/99/diff?format=json", "", "")

	// Cross-repository list: org/other only for bot.
	runGit(t, a.work, "push", "-q", a.bare("org/other"), "main", "feat")
	a.expect(201, "bot", "POST", "/repos/org/other/pulls", `{"title":"Other","source_branch":"feat","target_branch":"main"}`, "")
	var all []repoPullRequestResponse
	a.getJSON("bot", "/pulls?status=all", &all)
	if len(all) != 3 || all[0].Repo != "org/other" || all[0].Title != "Other" {
		t.Errorf("bot all = %+v", all)
	}
	a.getJSON("bot", "/pulls", &all)
	if len(all) != 1 || all[0].Repo != "org/other" || all[0].Status != "open" || all[0].HeadSHA != c2 || all[0].BaseSHA != c1 {
		t.Errorf("bot open = %+v", all)
	}
	a.getJSON("ops", "/pulls?status=all&limit=1&page=2", &all)
	if len(all) != 1 || all[0].Repo != "org/app" {
		t.Errorf("ops page 2 = %+v", all)
	}
	a.getJSON("ops", "/pulls?status=merged", &all)
	if len(all) != 1 || all[0].Number != 1 || all[0].HeadSHA != c2 {
		t.Errorf("ops merged = %+v", all)
	}
	a.getJSON("boss", "/pulls?status=all", &all)
	if len(all) != 0 {
		t.Errorf("boss = %+v", all)
	}
	a.expect(400, "ops", "GET", "/pulls?status=draft", "", "invalid_request")

	// X-Total-Count counts every match, ignoring the page.
	if w := a.do("bot", "GET", "/pulls?status=all&limit=1", ""); w.Code != 200 || w.Header().Get("X-Total-Count") != "3" {
		t.Errorf("bot total = %d %q", w.Code, w.Header().Get("X-Total-Count"))
	}
	a.getJSON("bot", "/pulls?status=all&repo=org/app", &all)
	if len(all) != 2 || all[0].Repo != "org/app" || all[1].Repo != "org/app" {
		t.Errorf("bot repo=org/app = %+v", all)
	}
	a.getJSON("bot", "/pulls?status=all&q=aGaIn", &all)
	if len(all) != 1 || all[0].Title != "Again" {
		t.Errorf("bot q=aGaIn = %+v", all)
	}
	a.getJSON("bot", "/pulls?status=all&q=feat2", &all)
	if len(all) != 1 || all[0].Title != "Again" {
		t.Errorf("bot q=feat2 = %+v", all)
	}
	if w := a.do("boss", "GET", "/pulls?status=all&repo=org/app", ""); w.Code != 200 || w.Header().Get("X-Total-Count") != "0" {
		t.Errorf("boss repo=org/app = %d %q %s", w.Code, w.Header().Get("X-Total-Count"), w.Body.String())
	}
}

func TestUpstreamPRDiffAPI(t *testing.T) {
	a := newBrowseAPI(t)
	c1, c2 := a.seed()
	a.expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, "")
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}

	// The fixture's commits are not local: the forge's files are used.
	var d domain.StructuredDiff
	a.getJSON("ops", "/repos/org/app/upstream/prs/1/diff", &d)
	if d.HeadSHA != forgetest.PRHeadSHA || d.BaseSHA != forgetest.PRBaseSHA {
		t.Errorf("forge diff = %+v", d)
	}
	forgetest.CheckPRDiff(t, &d)
	a.getJSON("ops", "/repos/org/app/upstream/prs/1/diff?path=gone.txt&full=true", &d)
	if len(d.Files) != 1 || d.Files[0].Path != "gone.txt" {
		t.Errorf("forge file diff = %+v", d)
	}

	// Synced commits are diffed locally.
	local := forgetest.FixturePRs(ref)[0]
	local.Number, local.BaseSHA, local.HeadSHA = 7, c1, c2
	a.f.PutPR(ref, local)
	a.getJSON("ops", "/repos/org/app/upstream/prs/7/diff", &d)
	if d.BaseSHA != c1 || d.HeadSHA != c2 || d.MergeBaseSHA != c1 || d.TotalFiles != 2 {
		t.Errorf("local diff = %+v", d)
	}

	a.expect(403, "boss", "GET", "/repos/org/app/upstream/prs/1/diff", "", "forbidden")
	a.expect(404, "ops", "GET", "/repos/org/app/upstream/prs/99/diff", "", "not_found")
	a.expect(400, "ops", "GET", "/repos/org/app/upstream/prs/1/diff?full=true", "", "needs path")
}

func TestReviewSummary(t *testing.T) {
	rv := func(author string, s domain.ReviewState) *domain.PullRequestReview {
		return &domain.PullRequestReview{AuthorID: author, State: s}
	}
	for _, tc := range []struct {
		name    string
		reviews []*domain.PullRequestReview
		want    string
	}{
		{"none", nil, ""},
		{"comments", []*domain.PullRequestReview{rv("a", domain.ReviewStateCommented)}, "commented"},
		{"approved", []*domain.PullRequestReview{rv("a", domain.ReviewStateCommented), rv("b", domain.ReviewStateApproved)}, "approved"},
		{"changes win", []*domain.PullRequestReview{rv("a", domain.ReviewStateApproved), rv("b", domain.ReviewStateChangesRequested)}, "changes_requested"},
		{"latest verdict counts", []*domain.PullRequestReview{rv("a", domain.ReviewStateChangesRequested), rv("a", domain.ReviewStateApproved)}, "approved"},
		{"comment keeps verdict", []*domain.PullRequestReview{rv("a", domain.ReviewStateChangesRequested), rv("a", domain.ReviewStateCommented)}, "changes_requested"},
	} {
		if got := reviewSummary(tc.reviews); got != tc.want {
			t.Errorf("%s: reviewSummary = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPullsCIState(t *testing.T) {
	a := newBrowseAPI(t)
	_, c2 := a.seed()
	a.expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, "")
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	a.expect(201, "bot", "POST", "/repos/org/app/pulls", `{"title":"Feat","source_branch":"feat","target_branch":"main"}`, "")
	// org/other has no upstream: no CI state.
	runGit(t, a.work, "push", "-q", a.bare("org/other"), "main", "feat")
	a.expect(201, "bot", "POST", "/repos/org/other/pulls", `{"title":"Other","source_branch":"feat","target_branch":"main"}`, "")

	ciStates := func(user string) map[string]string {
		t.Helper()
		var all []repoPullRequestResponse
		a.getJSON(user, "/pulls", &all)
		out := map[string]string{}
		for _, pr := range all {
			out[pr.Repo] = pr.CIState
		}
		return out
	}

	// Not read from the forge yet.
	if got := ciStates("bot"); got["org/app"] != "unknown" || got["org/other"] != "" {
		t.Errorf("unknown commit = %v", got)
	}

	a.f.PutChecks(ref, c2, []domain.ForgeCheck{
		{Name: "lint", State: "success", Status: "completed", Conclusion: "success", CheckID: 1},
		{Name: "test", State: "failure", Status: "completed", Conclusion: "failure", CheckID: 2},
	})
	// Reading the checks refreshes the cached summary.
	a.expect(200, "ops", "GET", "/repos/org/app/ci/checks?sha="+c2, "", `"failed":1`)
	if got := ciStates("ops"); got["org/app"] != "failing" {
		t.Errorf("failing = %v", got)
	}

	// The index is served from the cache, not the forge.
	a.f.PutChecks(ref, c2, []domain.ForgeCheck{{Name: "lint", State: "success", Status: "completed", Conclusion: "success", CheckID: 1}})
	if got := ciStates("bot"); got["org/app"] != "failing" || got["org/other"] != "" {
		t.Errorf("cached = %v", got)
	}
	a.expect(200, "ops", "GET", "/repos/org/app/ci/checks?sha="+c2, "", `"passed":1`)
	if got := ciStates("bot"); got["org/app"] != "success" {
		t.Errorf("success = %v", got)
	}
	if body := a.expect(200, "bot", "GET", "/pulls?status=all", "", ""); strings.Count(body, `"ci_state"`) != 1 {
		t.Errorf("ci_state only on the open upstream entry: %s", body)
	}
}

// A forge that does not answer must not hold up the list; its states show up
// once it does.
func TestPullsDoNotWaitForForge(t *testing.T) {
	a := newBrowseAPI(t)
	_, c2 := a.seed()
	a.expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, "")
	const prs = 30
	for i := range prs {
		branch := fmt.Sprintf("topic/%d", i)
		runGit(t, a.bare("org/app"), "branch", branch, c2)
		a.expect(201, "bot", "POST", "/repos/org/app/pulls", `{"title":"T","source_branch":"`+branch+`","target_branch":"main"}`, "")
	}
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	a.f.PutChecks(ref, c2, []domain.ForgeCheck{{Name: "lint", State: "success", CheckID: 1}})
	release := a.f.BlockChecks()
	defer release()

	list := func() []repoPullRequestResponse {
		t.Helper()
		var all []repoPullRequestResponse
		a.getJSON("bot", "/pulls", &all)
		if len(all) != prs {
			t.Fatalf("listed %d pull requests, want %d", len(all), prs)
		}
		return all
	}
	// The best of a few tries, so that a busy test machine does not count.
	best := time.Hour
	for range 5 {
		start := time.Now()
		all := list()
		best = min(best, time.Since(start))
		for _, pr := range all {
			if pr.CIState != "unknown" || pr.HeadSHA != c2 || pr.BaseSHA == "" {
				t.Fatalf("while the forge is blocked: %+v", pr)
			}
		}
	}
	t.Logf("GET /pulls took %s", best)
	if best >= 200*time.Millisecond {
		t.Errorf("GET /pulls took %s with the forge blocked, want under 200ms", best)
	}
	release()
	deadline := time.Now().Add(5 * time.Second)
	for list()[0].CIState != "success" {
		if time.Now().After(deadline) {
			t.Fatal("the background refresh did not fill in the state")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := a.f.ChecksCalls(); n != 1 {
		t.Errorf("forge asked %d times for one commit, want 1", n)
	}
}
