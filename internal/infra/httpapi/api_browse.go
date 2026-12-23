package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"charm.land/log/v2"
	"github.com/gorilla/mux"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	gitpkg "github.com/Work-Fort/Combine/internal/infra/git"
)

// Read-only browsing routes of the web UI: refs, commits, compare and file
// line windows. All need repo:read.

const (
	// maxBlobWindow bounds the lines of one blobs/lines request.
	maxBlobWindow = 500
	// maxCompareCommits bounds the commits a compare lists.
	maxCompareCommits = 250
	// maxRepoPath bounds file paths in queries.
	maxRepoPath = 4096
)

// registerBrowseRoutes registers the browsing routes. They must come before
// the catch-all /repos/{repo} routes.
func registerBrowseRoutes(r *mux.Router) {
	r.HandleFunc("/repos/{repo:.+}/branches", handleListBranches).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/tags", handleListTags).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/commits", handleListCommits).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/commits/{sha:[^/]+}", handleGetCommit).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/compare", handleCompare).Methods("GET")
	r.HandleFunc("/repos/{repo:.+}/blobs/lines", handleBlobLines).Methods("GET")
}

// RegisterAllPullRequestRoutes registers the cross-repository pull request
// list.
func RegisterAllPullRequestRoutes(r *mux.Router) {
	r.HandleFunc("/pulls", handleListAllPullRequests).Methods("GET")
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"code": code, "error": msg})
}

// openBrowseRepo checks repo:read and opens the repository.
func openBrowseRepo(w http.ResponseWriter, r *http.Request) (string, *gitpkg.Repository, bool) {
	ctx := r.Context()
	name := mux.Vars(r)["repo"]
	if !authorize(ctx, "repo:read", name, "") {
		writeAPIError(w, http.StatusForbidden, "forbidden", "forbidden")
		return "", nil, false
	}
	be := backend.FromContext(ctx)
	if _, err := be.Repository(ctx, name); err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", "repository not found")
		return "", nil, false
	}
	repo, err := be.OpenRepo(name)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not_found", "repository not found")
		return "", nil, false
	}
	return name, repo, true
}

// writeGitError maps errors of git browsing helpers.
func writeGitError(w http.ResponseWriter, r *http.Request, err error, what string) {
	switch {
	case errors.Is(err, gitpkg.ErrRevisionNotExist), errors.Is(err, gitpkg.ErrReferenceNotExist):
		writeAPIError(w, http.StatusNotFound, "ref_not_found", what+" not found")
	case errors.Is(err, gitpkg.ErrFileNotFound):
		writeAPIError(w, http.StatusNotFound, "path_not_found", "path not found")
	case errors.Is(err, gitpkg.ErrNotBlob):
		writeAPIError(w, http.StatusBadRequest, "not_a_file", "path is not a file")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeAPIError(w, http.StatusGatewayTimeout, "timeout", "request timed out")
	default:
		log.FromContext(r.Context()).Error("git browse failed", "err", err)
		writeAPIError(w, http.StatusInternalServerError, "internal", "git request failed")
	}
}

// validRepoPath accepts relative, clean file paths.
func validRepoPath(p string) bool {
	if p == "" || len(p) > maxRepoPath || strings.ContainsAny(p, "\x00\n\r") || strings.HasPrefix(p, "/") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// diffLimitsFromQuery reads ?path= and ?full=true. full needs path.
func diffLimitsFromQuery(w http.ResponseWriter, r *http.Request) (domain.DiffLimits, bool) {
	q := r.URL.Query()
	path := q.Get("path")
	if path != "" && !validRepoPath(path) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "invalid path")
		return domain.DiffLimits{}, false
	}
	full := false
	if raw := q.Get("full"); raw != "" {
		var err error
		if full, err = strconv.ParseBool(raw); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "full must be true or false")
			return domain.DiffLimits{}, false
		}
	}
	if full {
		if path == "" {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "full=true needs path")
			return domain.DiffLimits{}, false
		}
		return domain.FullFileDiffLimits(path), true
	}
	return domain.DefaultDiffLimits(path), true
}

// queryInt reads a positive integer query parameter, def if unset.
func queryInt(w http.ResponseWriter, r *http.Request, key string, def, maxVal int) (int, bool) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", key+" must be a positive integer")
		return 0, false
	}
	if maxVal > 0 && n > maxVal {
		n = maxVal
	}
	return n, true
}

type branchResponse struct {
	Name      string `json:"name"`
	SHA       string `json:"sha"`
	IsDefault bool   `json:"is_default"`
}

type tagResponse struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

func handleListBranches(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := openBrowseRepo(w, r)
	if !ok {
		return
	}
	refs, err := repo.ListRefs(r.Context(), "refs/heads/")
	if err != nil {
		writeGitError(w, r, err, "branch")
		return
	}
	def := repo.DefaultBranch()
	out := make([]branchResponse, 0, len(refs))
	for _, ref := range refs {
		out = append(out, branchResponse{Name: ref.Name, SHA: ref.SHA, IsDefault: ref.Name == def})
	}
	writeJSON(w, http.StatusOK, out)
}

func handleListTags(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := openBrowseRepo(w, r)
	if !ok {
		return
	}
	refs, err := repo.ListRefs(r.Context(), "refs/tags/")
	if err != nil {
		writeGitError(w, r, err, "tag")
		return
	}
	out := make([]tagResponse, 0, len(refs))
	for _, ref := range refs {
		out = append(out, tagResponse{Name: ref.Name, SHA: ref.SHA})
	}
	writeJSON(w, http.StatusOK, out)
}

type commitListResponse struct {
	Ref     string              `json:"ref"`
	Page    int                 `json:"page"`
	Limit   int                 `json:"limit"`
	HasMore bool                `json:"has_more"`
	Commits []gitpkg.CommitInfo `json:"commits"`
}

func handleListCommits(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := openBrowseRepo(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	page, ok := queryInt(w, r, "page", 1, 0)
	if !ok {
		return
	}
	limit, ok := queryInt(w, r, "limit", 30, 100)
	if !ok {
		return
	}
	ref := r.URL.Query().Get("ref")
	explicit := ref != ""
	if !explicit {
		ref = repo.DefaultBranch()
	}
	resp := commitListResponse{Ref: ref, Page: page, Limit: limit, Commits: []gitpkg.CommitInfo{}}
	sha, err := repo.ResolveCommit(ctx, ref)
	if err != nil {
		if !explicit && errors.Is(err, gitpkg.ErrRevisionNotExist) {
			// An empty repository has no commits yet.
			writeJSON(w, http.StatusOK, resp)
			return
		}
		writeGitError(w, r, err, "ref")
		return
	}
	commits, err := repo.CommitLog(ctx, []string{sha}, (page-1)*limit, limit+1)
	if err != nil {
		writeGitError(w, r, err, "ref")
		return
	}
	if len(commits) > limit {
		commits, resp.HasMore = commits[:limit], true
	}
	resp.Commits = commits
	writeJSON(w, http.StatusOK, resp)
}

type commitDetailResponse struct {
	Commit gitpkg.CommitInfo      `json:"commit"`
	Diff   *domain.StructuredDiff `json:"diff"`
}

func handleGetCommit(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := openBrowseRepo(w, r)
	if !ok {
		return
	}
	lim, ok := diffLimitsFromQuery(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	sha, err := repo.ResolveCommit(ctx, mux.Vars(r)["sha"])
	if err != nil {
		writeGitError(w, r, err, "commit")
		return
	}
	commits, err := repo.CommitLog(ctx, []string{sha}, 0, 1)
	if err != nil || len(commits) != 1 {
		if err == nil {
			err = gitpkg.ErrRevisionNotExist
		}
		writeGitError(w, r, err, "commit")
		return
	}
	c := commits[0]
	parent := ""
	if len(c.Parents) > 0 {
		parent = c.Parents[0]
	} else if parent, err = repo.EmptyTree(ctx); err != nil {
		writeGitError(w, r, err, "commit")
		return
	}
	diff, err := repo.StructuredDiff(ctx, parent, sha, lim)
	if err != nil {
		writeGitError(w, r, err, "commit")
		return
	}
	diff.BaseSHA, diff.HeadSHA = parent, sha
	writeJSON(w, http.StatusOK, commitDetailResponse{Commit: c, Diff: diff})
}

// Compare modes.
const (
	compareThreeDot = "three_dot"
	compareTwoDot   = "two_dot"
)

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

func handleCompare(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := openBrowseRepo(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	headRef := q.Get("head")
	if headRef == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "head is required")
		return
	}
	baseRef := q.Get("base")
	if baseRef == "" {
		baseRef = repo.DefaultBranch()
	}
	mode := q.Get("mode")
	if mode == "" {
		mode = compareThreeDot
	}
	if mode != compareThreeDot && mode != compareTwoDot {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "mode must be three_dot or two_dot")
		return
	}
	lim, ok := diffLimitsFromQuery(w, r)
	if !ok {
		return
	}
	baseSHA, err := repo.ResolveCommit(ctx, baseRef)
	if err != nil {
		writeGitError(w, r, err, "base")
		return
	}
	headSHA, err := repo.ResolveCommit(ctx, headRef)
	if err != nil {
		writeGitError(w, r, err, "head")
		return
	}
	mb, err := repo.MergeBaseOf(ctx, baseSHA, headSHA)
	if err != nil {
		writeGitError(w, r, err, "base")
		return
	}
	from := baseSHA
	if mode == compareThreeDot {
		if mb == "" {
			writeAPIError(w, http.StatusUnprocessableEntity, "no_merge_base", "base and head share no history; use mode=two_dot")
			return
		}
		from = mb
	}
	diff, err := repo.StructuredDiff(ctx, from, headSHA, lim)
	if err != nil {
		writeGitError(w, r, err, "head")
		return
	}
	diff.BaseSHA, diff.HeadSHA = baseSHA, headSHA
	if mode == compareThreeDot {
		diff.MergeBaseSHA = mb
	}
	revs := []string{headSHA, "^" + baseSHA}
	commits, err := repo.CommitLog(ctx, revs, 0, maxCompareCommits)
	if err != nil {
		writeGitError(w, r, err, "head")
		return
	}
	total, err := repo.CountRevs(ctx, revs)
	if err != nil {
		writeGitError(w, r, err, "head")
		return
	}
	writeJSON(w, http.StatusOK, compareResponse{
		BaseRef: baseRef, HeadRef: headRef, Mode: mode, BaseSHA: baseSHA, HeadSHA: headSHA, MergeBaseSHA: mb,
		TotalCommits: total, Commits: commits, Diff: diff,
	})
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

func handleBlobLines(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := openBrowseRepo(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	path := q.Get("path")
	if !validRepoPath(path) {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "path is required and must be a relative file path")
		return
	}
	start, ok := queryInt(w, r, "start", 1, 0)
	if !ok {
		return
	}
	end, ok := queryInt(w, r, "end", start+maxBlobWindow-1, 0)
	if !ok {
		return
	}
	if end < start {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "end must not be before start")
		return
	}
	end = min(end, start+maxBlobWindow-1)
	ref := q.Get("ref")
	if ref == "" {
		ref = repo.DefaultBranch()
	}
	sha, err := repo.ResolveCommit(ctx, ref)
	if err != nil {
		writeGitError(w, r, err, "ref")
		return
	}
	res, err := repo.BlobLines(ctx, sha, path, start, end)
	if err != nil {
		writeGitError(w, r, err, "ref")
		return
	}
	writeJSON(w, http.StatusOK, blobLinesResponse{
		Ref: ref, ResolvedSHA: sha, Path: path, TotalLines: res.TotalLines, IsBinary: res.IsBinary,
		EOF: res.IsBinary || end >= res.TotalLines, Lines: res.Lines,
	})
}

type repoPullRequestResponse struct {
	Repo string `json:"repo"`
	pullRequestResponse
	// ReviewState sums up the reviews: changes_requested when a reviewer's
	// latest verdict asks for changes, else approved when one approves, else
	// commented when there are only comments; empty without reviews.
	ReviewState string `json:"review_state,omitempty"`
	// CIState sums up the upstream forge checks of an open pull request's
	// head: success, failing or pending, or unknown while Combine has not
	// read them; empty without checks or upstream. It is the last known
	// state, refreshed in the background.
	CIState string `json:"ci_state,omitempty"`
}

// reviewSummary sums up reviews (oldest first) as in repoPullRequestResponse.
func reviewSummary(reviews []*domain.PullRequestReview) string {
	verdicts := map[string]domain.ReviewState{}
	commented := false
	for _, rv := range reviews {
		switch rv.State {
		case domain.ReviewStateApproved, domain.ReviewStateChangesRequested:
			verdicts[rv.AuthorID] = rv.State
		case domain.ReviewStateCommented:
			commented = true
		}
	}
	approved := false
	for _, v := range verdicts {
		if v == domain.ReviewStateChangesRequested {
			return string(domain.ReviewStateChangesRequested)
		}
		approved = true
	}
	switch {
	case approved:
		return string(domain.ReviewStateApproved)
	case commented:
		return string(domain.ReviewStateCommented)
	}
	return ""
}

func handleListAllPullRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	store := domain.StoreFromContext(ctx)
	be := backend.FromContext(ctx)
	opts := domain.AllPullRequestsOptions{}
	switch status := r.URL.Query().Get("status"); status {
	case "", "open":
		s := domain.PullRequestStatusOpen
		opts.Status = &s
	case "closed", "merged":
		s := domain.PullRequestStatus(status)
		opts.Status = &s
	case "all":
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "status must be open, closed, merged or all")
		return
	}
	page, ok := queryInt(w, r, "page", 1, 0)
	if !ok {
		return
	}
	limit, ok := queryInt(w, r, "limit", 50, 200)
	if !ok {
		return
	}
	opts.Limit, opts.Offset = limit, (page-1)*limit
	opts.Query = strings.TrimSpace(r.URL.Query().Get("q"))
	repoFilter := r.URL.Query().Get("repo")

	repos, err := be.Repositories(ctx)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal", "failed to list repositories")
		return
	}
	names := map[int64]string{}
	// ciRepos are the repositories whose forge CI state the caller may read.
	ciRepos := map[string]bool{}
	for _, repo := range repos {
		if repoFilter != "" && repo.Name != repoFilter {
			continue
		}
		if authorize(ctx, "pr:read", repo.Name, "") {
			names[repo.ID] = repo.Name
			opts.RepoIDs = append(opts.RepoIDs, repo.ID)
			if repo.UpstreamURL != "" && authorize(ctx, "repo:read", repo.Name, "") {
				ciRepos[repo.Name] = true
			}
		}
	}
	prs, err := store.ListAllPullRequests(ctx, opts)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal", "failed to list pull requests")
		return
	}
	total, err := store.CountAllPullRequests(ctx, opts)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal", "failed to count pull requests")
		return
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	out := make([]repoPullRequestResponse, 0, len(prs))
	prIDs := make([]int64, len(prs))
	for i, pr := range prs {
		prIDs[i] = pr.ID
	}
	reviews, err := store.ListReviewVerdicts(ctx, prIDs)
	if err != nil {
		log.FromContext(ctx).Warn("failed to list reviews of pull requests", "err", err)
	}
	tips := openPullRequestTips(ctx, be, prs, names)
	for _, pr := range prs {
		item := repoPullRequestResponse{Repo: names[pr.RepoID], pullRequestResponse: prToResponse(ctx, store, pr)}
		if pr.Status == domain.PullRequestStatusOpen {
			// Open pull requests carry their branch tips, as GET .../pulls/{n}.
			item.BaseSHA, item.HeadSHA = tips[pr.RepoID][pr.TargetBranch], tips[pr.RepoID][pr.SourceBranch]
		}
		item.ReviewState = reviewSummary(reviews[pr.ID])
		out = append(out, item)
	}
	addCIStates(be, out, ciRepos)
	writeJSON(w, http.StatusOK, out)
}

// addCIStates fills in the CI state of the open pull requests of a page in
// one batch lookup.
func addCIStates(be *backend.Backend, items []repoPullRequestResponse, repos map[string]bool) {
	if be == nil {
		return
	}
	var keys []backend.ForgeCIStateKey
	for _, item := range items {
		if item.Status == string(domain.PullRequestStatusOpen) && item.HeadSHA != "" && repos[item.Repo] {
			keys = append(keys, backend.ForgeCIStateKey{Repo: item.Repo, SHA: item.HeadSHA})
		}
	}
	if len(keys) == 0 {
		return
	}
	states := be.ForgeCIStates(keys)
	for i := range items {
		items[i].CIState = states[backend.ForgeCIStateKey{Repo: items[i].Repo, SHA: items[i].HeadSHA}]
	}
}

// openPullRequestTips resolves the target and source branch tips of the open
// pull requests of a page, by repository ID and branch, with one git call per
// repository. Missing branches are left out.
func openPullRequestTips(ctx context.Context, be *backend.Backend, prs []*domain.PullRequest, names map[int64]string) map[int64]map[string]string {
	out := map[int64]map[string]string{}
	if be == nil {
		return out
	}
	branches := map[int64][]string{}
	for _, pr := range prs {
		if pr.Status == domain.PullRequestStatusOpen {
			branches[pr.RepoID] = append(branches[pr.RepoID], pr.TargetBranch, pr.SourceBranch)
		}
	}
	for id, list := range branches {
		repo, err := be.OpenRepo(names[id])
		if err != nil {
			continue
		}
		tips, err := repo.BranchTips(ctx, list)
		if err != nil {
			log.FromContext(ctx).Warn("failed to read branch tips", "repo", names[id], "err", err)
			continue
		}
		out[id] = tips
	}
	return out
}

// repoDefaultBranch returns the default branch of a repository, or "".
func repoDefaultBranch(be *backend.Backend, name string) string {
	if be == nil {
		return ""
	}
	repo, err := be.OpenRepo(name)
	if err != nil {
		return ""
	}
	return repo.DefaultBranch()
}
