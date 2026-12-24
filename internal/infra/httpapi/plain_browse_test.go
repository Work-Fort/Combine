package web

import (
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
)

// The answers of api_browse.go before they had Proto types.

type branchResponse struct {
	Name      string `json:"name"`
	SHA       string `json:"sha"`
	IsDefault bool   `json:"is_default"`
}

type tagResponse struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

type commitListResponse struct {
	Ref     string              `json:"ref"`
	Page    int                 `json:"page"`
	Limit   int                 `json:"limit"`
	HasMore bool                `json:"has_more"`
	Commits []gitpkg.CommitInfo `json:"commits"`
}

type commitDetailResponse struct {
	Commit gitpkg.CommitInfo      `json:"commit"`
	Diff   *domain.StructuredDiff `json:"diff"`
}

type compareResponse struct {
	BaseRef      string                 `json:"base_ref"`
	HeadRef      string                 `json:"head_ref"`
	Mode         string                 `json:"mode"`
	BaseSHA      string                 `json:"base_sha"`
	HeadSHA      string                 `json:"head_sha"`
	MergeBaseSHA string                 `json:"merge_base_sha,omitempty"`
	TotalCommits int                    `json:"total_commits"`
	Commits      []gitpkg.CommitInfo    `json:"commits"`
	Diff         *domain.StructuredDiff `json:"diff"`
}

type blobLinesResponse struct {
	Ref         string            `json:"ref"`
	ResolvedSHA string            `json:"resolved_sha"`
	Path        string            `json:"path"`
	TotalLines  int               `json:"total_lines"`
	IsBinary    bool              `json:"is_binary"`
	EOF         bool              `json:"eof"`
	Lines       []gitpkg.BlobLine `json:"lines"`
}

func TestBrowseAnswersStayPlain(t *testing.T) {
	samePlain(t, map[string]string{"code": "c", "error": "e"}, &combinev1.ApiError{Code: "c", Error: "e"})
	samePlain(t, branchResponse{Name: "main", SHA: "a"}, &combinev1.RepoBranch{Name: "main", Sha: "a"})
	samePlain(t, tagResponse{Name: "v1", SHA: "a"}, &combinev1.RepoTag{Name: "v1", Sha: "a"})

	emptyDiff := &domain.StructuredDiff{Files: []domain.DiffFile{{Hunks: []domain.DiffHunk{}}, {Hunks: []domain.DiffHunk{{Lines: []domain.DiffLine{{}}}}}}}
	samePlainFor(t, same, diffToProto, emptyDiff)
	samePlainFor(t, same, diffToProto, &domain.StructuredDiff{Files: []domain.DiffFile{}})
	samePlainFor(t, same, commitToProto, gitpkg.CommitInfo{Parents: []string{}})
	samePlainFor(t, same, fileLineToProto, gitpkg.BlobLine{})

	commits, diff := []gitpkg.CommitInfo{filled[gitpkg.CommitInfo]()}, filled[*domain.StructuredDiff]()
	samePlain(t, commitListResponse{Ref: "main", Page: 1, Limit: 30, Commits: []gitpkg.CommitInfo{}},
		&combinev1.ListRepoCommitsResponse{Ref: "main", Page: 1, Limit: 30})
	samePlain(t, commitListResponse{HasMore: true, Commits: commits},
		&combinev1.ListRepoCommitsResponse{HasMore: true, Commits: protoList(commits, commitToProto)})
	samePlain(t, commitDetailResponse{Commit: commits[0], Diff: diff},
		&combinev1.GetRepoCommitResponse{Commit: commitToProto(commits[0]), Diff: diffToProto(diff)})
	samePlain(t, compareResponse{Commits: []gitpkg.CommitInfo{}, Diff: diff}, &combinev1.CompareRefsResponse{Diff: diffToProto(diff)})
	samePlain(t, compareResponse{BaseRef: "a", HeadRef: "b", Mode: "m", BaseSHA: "1", HeadSHA: "2", MergeBaseSHA: "3", TotalCommits: 4, Commits: commits, Diff: diff},
		&combinev1.CompareRefsResponse{
			BaseRef: "a", HeadRef: "b", Mode: "m", BaseSha: "1", HeadSha: "2", MergeBaseSha: "3", TotalCommits: 4,
			Commits: protoList(commits, commitToProto), Diff: diffToProto(diff),
		})
	samePlain(t, blobLinesResponse{Lines: []gitpkg.BlobLine{}}, &combinev1.ListFileLinesResponse{})
	line := filled[gitpkg.BlobLine]()
	samePlain(t, blobLinesResponse{Ref: "a", ResolvedSHA: "b", Path: "c", TotalLines: 1, IsBinary: true, EOF: true, Lines: []gitpkg.BlobLine{line}},
		&combinev1.ListFileLinesResponse{
			Ref: "a", ResolvedSha: "b", Path: "c", TotalLines: 1, IsBinary: true, Eof: true, Lines: protoList([]gitpkg.BlobLine{line}, fileLineToProto),
		})

	// Text that isn't UTF-8 is sent with the replacement character, as before.
	bad := gitpkg.BlobLine{Line: 1, Content: "a\xffb<&>"}
	samePlain(t, bad, fileLineToProto(bad))
}

// A Timestamp has no time zone, so commit dates are sent in UTC.
func TestCommitDatesAreUTC(t *testing.T) {
	t.Setenv("GIT_AUTHOR_DATE", "2026-12-24T03:00:00-07:00")
	a := newBrowseAPI(t)
	_, sha := a.seed()
	a.expect(201, "bot", "POST", "/repos/org/app/pulls", `{"title":"T","source_branch":"feat","target_branch":"main"}`, "")
	for _, path := range []string{"commits?ref=feat", "commits/" + sha, "compare?base=main&head=feat", "pulls/1/commits"} {
		body := a.expect(200, "bot", "GET", "/repos/org/app/"+path, "", `"date":"2026-12-24T10:00:00Z"`)
		if strings.Contains(body, "-07:00") {
			t.Errorf("%s = %s, want dates in UTC only", path, body)
		}
	}
}
