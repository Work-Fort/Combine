package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

type e2eDiffLine struct {
	Type    string `json:"type"`
	OldLine int    `json:"old_line"`
	NewLine int    `json:"new_line"`
	Content string `json:"content"`
}

type e2eDiff struct {
	BaseSHA      string `json:"base_sha"`
	HeadSHA      string `json:"head_sha"`
	MergeBaseSHA string `json:"merge_base_sha"`
	Truncated    bool   `json:"truncated"`
	TotalFiles   int    `json:"total_files"`
	Files        []struct {
		Path        string `json:"path"`
		Status      string `json:"status"`
		IsBinary    bool   `json:"is_binary"`
		IsTruncated bool   `json:"is_truncated"`
		Additions   int    `json:"additions"`
		Deletions   int    `json:"deletions"`
		Hunks       []struct {
			Header string        `json:"header"`
			Lines  []e2eDiffLine `json:"lines"`
		} `json:"hunks"`
	} `json:"files"`
}

func uiGetJSON(t *testing.T, client *harness.APIClient, path string, out any) {
	t.Helper()
	resp := client.DoRequest(t, "GET", path, nil)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("decode %s: %v: %s", path, err, body)
	}
}

func uiExpectStatus(t *testing.T, client *harness.APIClient, path string, want int) {
	t.Helper()
	resp := client.DoRequest(t, "GET", path, nil)
	resp.Body.Close()
	if resp.StatusCode != want {
		t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
	}
}

// TestUIBackendAPIs drives the web UI's read APIs end to end: refs,
// commits, compare, line windows, structured PR diffs that outlive their
// branch, and the cross-repository pull request list.
func TestUIBackendAPIs(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemon(t, combineBin)
	client := d.APIClient(t, "testuser")
	client.CreateRepo(t, "ui-test", false)

	repoDir := t.TempDir()
	harness.GitInit(t, repoDir)
	var sb strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	harness.GitAddCommit(t, repoDir, "notes.txt", sb.String(), "initial")
	sshURL := fmt.Sprintf("ssh://127.0.0.1:%s/ui-test", sshPort(d.SSHAddr))
	harness.GitAddRemote(t, repoDir, "origin", sshURL)
	harness.GitPush(t, repoDir, d.PrivKeyPath, "origin", "main")

	harness.GitCheckoutBranch(t, repoDir, "feature")
	harness.GitAddCommit(t, repoDir, "notes.txt", strings.Replace(sb.String(), "line 20\n", "line twenty\n", 1), "edit line 20")
	harness.GitPushBranch(t, repoDir, d.PrivKeyPath, "origin", "feature")

	var repo map[string]any
	uiGetJSON(t, client, "/api/v1/repos/ui-test", &repo)
	if repo["default_branch"] != "main" {
		t.Errorf("default_branch = %v", repo["default_branch"])
	}

	var branches []struct {
		Name      string `json:"name"`
		SHA       string `json:"sha"`
		IsDefault bool   `json:"is_default"`
	}
	uiGetJSON(t, client, "/api/v1/repos/ui-test/branches", &branches)
	if len(branches) != 2 || branches[0].Name != "feature" || !branches[1].IsDefault {
		t.Fatalf("branches = %+v", branches)
	}
	headSHA, baseSHA := branches[0].SHA, branches[1].SHA

	var commits struct {
		Ref     string `json:"ref"`
		Commits []struct {
			SHA     string   `json:"sha"`
			Message string   `json:"message"`
			Parents []string `json:"parents"`
		} `json:"commits"`
	}
	uiGetJSON(t, client, "/api/v1/repos/ui-test/commits?ref=feature", &commits)
	if len(commits.Commits) != 2 || commits.Commits[0].SHA != headSHA || commits.Commits[0].Parents[0] != baseSHA {
		t.Errorf("commits = %+v", commits)
	}

	var cmp struct {
		Mode         string  `json:"mode"`
		BaseRef      string  `json:"base_ref"`
		MergeBaseSHA string  `json:"merge_base_sha"`
		TotalCommits int     `json:"total_commits"`
		Diff         e2eDiff `json:"diff"`
	}
	uiGetJSON(t, client, "/api/v1/repos/ui-test/compare?head=feature", &cmp)
	if cmp.Mode != "three_dot" || cmp.BaseRef != "main" || cmp.MergeBaseSHA != baseSHA || cmp.TotalCommits != 1 ||
		cmp.Diff.TotalFiles != 1 || cmp.Diff.Files[0].Additions != 1 {
		t.Errorf("compare = %+v", cmp)
	}

	var lines struct {
		TotalLines int  `json:"total_lines"`
		EOF        bool `json:"eof"`
		Lines      []struct {
			Line    int    `json:"line"`
			Content string `json:"content"`
		} `json:"lines"`
	}
	uiGetJSON(t, client, "/api/v1/repos/ui-test/blobs/lines?ref=feature&path=notes.txt&start=19&end=21", &lines)
	if lines.TotalLines != 40 || lines.EOF || len(lines.Lines) != 3 || lines.Lines[1].Content != "line twenty" {
		t.Errorf("lines = %+v", lines)
	}
	uiExpectStatus(t, client, "/api/v1/repos/ui-test/blobs/lines?path=../notes.txt", http.StatusBadRequest)

	client.CreatePullRequest(t, "ui-test", "Edit", "", "feature", "main")
	if text := client.GetPullRequestDiff(t, "ui-test", 1); !strings.Contains(text, "+line twenty") {
		t.Errorf("text diff = %s", text)
	}
	var diff e2eDiff
	uiGetJSON(t, client, "/api/v1/repos/ui-test/pulls/1/diff?format=json", &diff)
	if diff.BaseSHA != baseSHA || diff.HeadSHA != headSHA || diff.TotalFiles != 1 || len(diff.Files[0].Hunks) != 1 {
		t.Fatalf("json diff = %+v", diff)
	}
	var added *e2eDiffLine
	for i, l := range diff.Files[0].Hunks[0].Lines {
		if l.Type == "add" {
			added = &diff.Files[0].Hunks[0].Lines[i]
		}
	}
	if added == nil || added.NewLine != 20 || added.Content != "line twenty" {
		t.Errorf("added line = %+v", added)
	}

	// After the merge and branch deletion the diff still works.
	client.MergePullRequest(t, "ui-test", 1, "merge")
	harness.GitPush(t, repoDir, d.PrivKeyPath, "origin", "--delete", "feature")
	var pr map[string]any
	uiGetJSON(t, client, "/api/v1/repos/ui-test/pulls/1", &pr)
	if pr["head_sha"] != headSHA || pr["base_sha"] != baseSHA {
		t.Errorf("merged PR = %v", pr)
	}
	diff = e2eDiff{}
	uiGetJSON(t, client, "/api/v1/repos/ui-test/pulls/1/diff?format=json&path=notes.txt&full=true", &diff)
	if diff.TotalFiles != 1 || diff.Files[0].Additions != 1 {
		t.Errorf("merged diff = %+v", diff)
	}

	var all []map[string]any
	uiGetJSON(t, client, "/api/v1/pulls?status=merged", &all)
	if len(all) != 1 || all[0]["repo"] != "ui-test" || all[0]["number"] != float64(1) {
		t.Errorf("all PRs = %v", all)
	}
}
