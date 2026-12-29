package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
)

// The slash commands that Combine offers in the shell, and the completions of
// their arguments. The contract is common/v1/command.proto in Proto.

const (
	// commandsPath is the path that /ui/health advertises.
	commandsPath           = "/api/v1/commands"
	repoCompletionsPath    = commandsPath + "/repos/completions"
	pullCompletionsPath    = commandsPath + "/pulls/completions"
	commandManifestVersion = 1

	// maxCompletionQuery is the most bytes a completion query may have.
	maxCompletionQuery = 256
	// maxCompletions is the highest limit of a completion request.
	maxCompletions = 15
	// maxCompletionText bounds the characters of a label or subtitle.
	maxCompletionText = 160
)

// RegisterCommandRoutes registers the slash command manifest and completions.
func RegisterCommandRoutes(r *mux.Router) {
	r.HandleFunc("/commands", handleCommandManifest).Methods("GET")
	r.HandleFunc("/commands/repos/completions", handleRepoCompletions).Methods("GET")
	r.HandleFunc("/commands/pulls/completions", handlePullCompletions).Methods("GET")
}

// commandManifest declares the commands. The routes are relative to uiRoute.
func commandManifest() *commonv1.SlashCommandManifest {
	return &commonv1.SlashCommandManifest{
		Version: commandManifestVersion,
		Commands: []*commonv1.SlashCommand{
			{
				Name:                "repo",
				Description:         "Jump to a Combine repository",
				Usage:               "/repo <repo>",
				ArgPlaceholder:      "<repo>",
				RequiresArg:         true,
				Action:              &commonv1.SlashCommandAction{Kind: "navigate", Route: "/repos/{arg}"},
				CompletionsEndpoint: proto.String(repoCompletionsPath),
			},
			{
				Name:           "pr",
				Description:    "Jump to a Combine pull request",
				Usage:          "/pr <repo>#<number>",
				ArgPlaceholder: "<repo>#<number>",
				RequiresArg:    true,
				// Every completion has its own route. This one searches, for
				// readers that don't know completions.
				Action:              &commonv1.SlashCommandAction{Kind: "navigate", Route: "/?q={arg}"},
				CompletionsEndpoint: proto.String(pullCompletionsPath),
			},
		},
	}
}

func handleCommandManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	writeProto(w, r, http.StatusOK, commandManifest())
}

// completionRequest reads q and limit, and refuses what the contract doesn't
// allow.
func completionRequest(w http.ResponseWriter, r *http.Request) (q string, limit int, ok bool) {
	query := r.URL.Query()
	q = query.Get("q")
	if len(q) > maxCompletionQuery || !utf8.ValidString(q) || strings.ContainsRune(q, 0) {
		writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "q must be at most 256 bytes of UTF-8")
		return "", 0, false
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 || limit > maxCompletions {
		writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "limit must be a number from 1 to 15")
		return "", 0, false
	}
	return strings.TrimSpace(q), limit, true
}

func writeCompletions(w http.ResponseWriter, r *http.Request, items []*commonv1.SlashCommandCompletion) {
	// The answer depends on the caller.
	w.Header().Set("Cache-Control", "no-store")
	writeProto(w, r, http.StatusOK, &commonv1.SlashCommandCompletionsResponse{Items: items})
}

func handleRepoCompletions(w http.ResponseWriter, r *http.Request) {
	q, limit, ok := completionRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	repos, err := backend.FromContext(ctx).Repositories(ctx)
	if err != nil {
		writeAPIError(w, r, http.StatusInternalServerError, "internal", "failed to list repositories")
		return
	}
	repos = slices.DeleteFunc(repos, func(repo *domain.Repo) bool {
		return repoMatch(repo.Name, q) == noMatch || !authorize(ctx, "repo:read", repo.Name, "")
	})
	slices.SortFunc(repos, func(a, b *domain.Repo) int {
		return cmp.Or(cmp.Compare(repoMatch(a.Name, q), repoMatch(b.Name, q)), cmp.Compare(a.Name, b.Name))
	})
	writeCompletions(w, r, protoList(repos[:min(limit, len(repos))], repoCompletion))
}

// How well the name of a repository matches a query, best first.
const (
	exactMatch = iota
	exactFoldMatch
	prefixMatch
	basePrefixMatch
	containsMatch
	noMatch
)

func repoMatch(name, q string) int {
	if name == q {
		return exactMatch
	}
	name, q = strings.ToLower(name), strings.ToLower(q)
	switch {
	case name == q:
		return exactFoldMatch
	case strings.HasPrefix(name, q):
		return prefixMatch
	case strings.HasPrefix(name[strings.LastIndexByte(name, '/')+1:], q):
		return basePrefixMatch
	case strings.Contains(name, q):
		return containsMatch
	}
	return noMatch
}

func repoCompletion(repo *domain.Repo) *commonv1.SlashCommandCompletion {
	out := &commonv1.SlashCommandCompletion{
		Id: repo.Name, Label: repo.Name, Subtitle: completionText(repo.Description), Route: repoRoute(repo.Name),
	}
	if repo.Private {
		out.Badge, out.Tone = "private", "neutral"
	}
	return out
}

// repoRoute is the route of a repository in the web UI, relative to uiRoute.
func repoRoute(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return "/repos/" + strings.Join(parts, "/")
}

// completionText makes one short line of plain text.
func completionText(s string) string {
	s = strings.Join(strings.Fields(sanitize.Text(s)), " ")
	if runes := []rune(s); len(runes) > maxCompletionText {
		return string(runes[:maxCompletionText-1]) + "…"
	}
	return s
}

func handlePullCompletions(w http.ResponseWriter, r *http.Request) {
	q, limit, ok := completionRequest(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	repos, err := backend.FromContext(ctx).Repositories(ctx)
	if err != nil {
		writeAPIError(w, r, http.StatusInternalServerError, "internal", "failed to list repositories")
		return
	}
	repos = slices.DeleteFunc(repos, func(repo *domain.Repo) bool {
		return !authorize(ctx, "repo:read", repo.Name, "") || !authorize(ctx, "pr:read", repo.Name, "")
	})
	store := domain.StoreFromContext(ctx)
	prs, err := findPulls(ctx, store, repos, q, limit)
	if err != nil {
		log.FromContext(ctx).Error("failed to complete pull requests", "err", err)
		writeAPIError(w, r, http.StatusInternalServerError, "internal", "failed to list pull requests")
		return
	}

	names := make(map[int64]string, len(repos))
	for _, repo := range repos {
		names[repo.ID] = repo.Name
	}
	authors := map[string]string{}
	writeCompletions(w, r, protoList(prs, func(pr *domain.PullRequest) *commonv1.SlashCommandCompletion {
		author, ok := authors[pr.AuthorID]
		if !ok {
			author = resolveIdentity(ctx, store, pr.AuthorID).GetUsername()
			authors[pr.AuthorID] = author
		}
		return pullCompletion(names[pr.RepoID], author, pr)
	}))
}

// findPulls finds up to limit pull requests of repos for q, best first: each
// step only adds what the ones before it left room for.
func findPulls(ctx context.Context, store domain.PullRequestStore, repos []*domain.Repo, q string, limit int) ([]*domain.PullRequest, error) {
	var found []*domain.PullRequest
	// add lists at most limit, which is enough even if all of found is among it.
	add := func(opts domain.AllPullRequestsOptions) error {
		if len(found) >= limit || len(opts.RepoIDs) == 0 {
			return nil
		}
		opts.Limit = limit
		prs, err := store.ListAllPullRequests(ctx, opts)
		for _, pr := range prs {
			if len(found) < limit && !slices.ContainsFunc(found, func(f *domain.PullRequest) bool { return f.ID == pr.ID }) {
				found = append(found, pr)
			}
		}
		return err
	}
	// addOpenFirst adds the open ones before the others.
	addOpenFirst := func(opts domain.AllPullRequestsOptions) error {
		open := domain.PullRequestStatusOpen
		first := opts
		first.Status = &open
		if err := add(first); err != nil {
			return err
		}
		return add(opts)
	}

	repoName, rest, qualified := strings.Cut(q, "#")
	if qualified && domain.ValidateRepoName(repoName) == nil {
		i := slices.IndexFunc(repos, func(repo *domain.Repo) bool { return repo.Name == repoName })
		if i >= 0 {
			repos = repos[i : i+1]
		}
		if isDigits(rest) {
			// A complete reference. Without that pull request there is no
			// answer, because the reader opens the first item.
			if i < 0 {
				return nil, nil
			}
			number, err := strconv.ParseInt(rest, 10, 64)
			if err != nil || strconv.FormatInt(number, 10) != rest {
				return nil, nil
			}
			pr, err := store.GetPullRequestByNumber(ctx, repos[0].ID, number)
			if errors.Is(err, domain.ErrPullRequestNotFound) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			found = append(found, pr)
			return found, addOpenFirst(domain.AllPullRequestsOptions{RepoIDs: repoIDs(repos), NumberPrefix: rest})
		}
		if i >= 0 {
			q = rest
		}
	}

	all := repoIDs(repos)
	if number := strings.TrimPrefix(q, "#"); isDigits(number) {
		if err := add(domain.AllPullRequestsOptions{RepoIDs: all, NumberPrefix: number}); err != nil {
			return nil, err
		}
	}
	if q != "" && !qualified {
		named := slices.DeleteFunc(slices.Clone(repos), func(repo *domain.Repo) bool { return repoMatch(repo.Name, q) == noMatch })
		if err := addOpenFirst(domain.AllPullRequestsOptions{RepoIDs: repoIDs(named)}); err != nil {
			return nil, err
		}
	}
	return found, addOpenFirst(domain.AllPullRequestsOptions{RepoIDs: all, Query: q})
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func repoIDs(repos []*domain.Repo) []int64 {
	ids := make([]int64, len(repos))
	for i, repo := range repos {
		ids[i] = repo.ID
	}
	return ids
}

// pullTones are the tones of the status badges.
var pullTones = map[domain.PullRequestStatus]string{
	domain.PullRequestStatusOpen:   "success",
	domain.PullRequestStatusMerged: "info",
	domain.PullRequestStatusClosed: "neutral",
}

func pullCompletion(repoName, author string, pr *domain.PullRequest) *commonv1.SlashCommandCompletion {
	number := strconv.FormatInt(pr.Number, 10)
	id := repoName + "#" + number
	subtitle := pr.SourceBranch + " → " + pr.TargetBranch
	if author != "" {
		subtitle += " · " + author
	}
	return &commonv1.SlashCommandCompletion{
		Id: id, Label: completionText(id + " — " + pr.Title), Subtitle: completionText(subtitle),
		Badge: string(pr.Status), Tone: pullTones[pr.Status], Route: repoRoute(repoName) + "/pulls/" + number,
	}
}
