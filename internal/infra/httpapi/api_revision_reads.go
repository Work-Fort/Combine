package web

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/revisions"
	"github.com/Work-Fort/Combine/internal/domain"
)

// registerRevisionReadRoutes registers the routes of combine/v1/revision_read.proto. Every
// answer has the same form, also without a sign-in, so they have their own middleware. They
// come before the other repository routes, whose names are greedy.
func registerRevisionReadRoutes(router *mux.Router, httpAuth *HTTPAuth) {
	route := func(path string, serve http.HandlerFunc) {
		router.Handle("/api/v1/repos/{repo:.+}/revisions/"+path, httpAuth.middleware(serve, func(w http.ResponseWriter, r *http.Request, status int, _ string) {
			switch status {
			case http.StatusInternalServerError:
				refuseRevisionRead(w, r, errors.New("cannot check the credential"))
			case http.StatusForbidden: // the name belongs to somebody else
				refuseRevisionRead(w, r, domain.ErrRevisionForbidden)
			default:
				refuseRevisionRead(w, r, domain.ErrUnauthorized)
			}
		})).Methods(http.MethodGet)
	}
	handle := func(path string, h func(*http.Request, *revisions.Service, url.Values) (proto.Message, error), params ...string) {
		route(path, func(w http.ResponseWriter, r *http.Request) {
			m, err := readRevision(r, h, params)
			if err != nil {
				refuseRevisionRead(w, r, err)
				return
			}
			answerRevisionRead(w, r, http.StatusOK, m)
		})
	}
	handle("resolve", handleResolveRevision, "ref")
	handle("{commit_sha:[^/]+}/tree", handleListRevisionTree, "repo_id", "path", "path_bytes", "limit", "page_token")
	handle("{commit_sha:[^/]+}/file", handleReadRevisionFile, "repo_id", "path", "path_bytes", "offset_bytes", "max_bytes")
	handle("{commit_sha:[^/]+}/search", handleSearchRevision, "repo_id", "query", "path_prefix", "case_sensitive", "limit", "page_token")
	route("{commit_sha:[^/]+}/download", handleDownloadRevisionFile)
}

// RevisionAccess says what the policy now gives the caller of ctx for a repository. It is
// the revisions.Authorizer of the server.
func RevisionAccess(ctx context.Context, repo string) (revisions.Access, error) {
	if _, ok := domain.CallerFromContext(ctx); !ok {
		return revisions.Access{}, domain.ErrUnauthorized
	}
	for _, capability := range policy.RepoCapabilities() {
		may, err := decide(ctx, capability, repo, "")
		if err != nil {
			return revisions.Access{}, err
		}
		if may {
			read, err := decide(ctx, "repo:read", repo, "")
			return revisions.Access{Read: read, See: true}, err
		}
	}
	return revisions.Access{}, nil
}

func readRevision(r *http.Request, h func(*http.Request, *revisions.Service, url.Values) (proto.Message, error), params []string) (proto.Message, error) {
	service, q, err := revisionCall(r, params)
	if err != nil {
		return nil, err
	}
	return h(r, service, q)
}

// revisionCall returns the service and the query, which may only have params.
func revisionCall(r *http.Request, params []string) (*revisions.Service, url.Values, error) {
	service := revisions.FromContext(r.Context())
	if service == nil {
		return nil, nil, errors.New("revision reads are not set up")
	}
	// Not r.URL.Query, which leaves out what it can't read.
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, nil, domain.ErrRevisionRequest
	}
	for name, values := range q {
		if !slices.Contains(params, name) || len(values) != 1 || !utf8.ValidString(values[0]) {
			return nil, nil, domain.ErrRevisionRequest
		}
	}
	return service, q, nil
}

// revisionRepo returns the name of the repository to act on. A name that can't be one of a
// repository becomes empty, which no repository has.
func revisionRepo(r *http.Request) string {
	name, ok := policyRepoName(mux.Vars(r)["repo"])
	if !ok {
		return ""
	}
	return name
}

// revisionPath reads path or path_bytes. Both together are refused even if one is empty,
// which can't be seen any more in a message.
func revisionPath(q url.Values) (path string, raw []byte, err error) {
	if q.Has("path") && q.Has("path_bytes") {
		return "", nil, domain.ErrRevisionRequest
	}
	text := q.Get("path_bytes")
	raw, err = base64.RawURLEncoding.DecodeString(text)
	// The decoder skips line breaks and ignores spare bits, so only the same text is exact.
	if err != nil || base64.RawURLEncoding.EncodeToString(raw) != text {
		return "", nil, domain.ErrRevisionRequest
	}
	return q.Get("path"), raw, nil
}

// exactPath returns the bytes of the path in a request.
func exactPath(m interface {
	GetPath() string
	GetPathBytes() []byte
},
) string {
	if p := m.GetPath(); p != "" {
		return p
	}
	return string(m.GetPathBytes())
}

// revisionNumber reads a number that isn't negative, 0 if it is missing.
func revisionNumber(q url.Values, name string, bits int) (int64, error) {
	raw := q.Get(name)
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, bits)
	if err != nil || n < 0 || raw[0] < '0' || raw[0] > '9' {
		return 0, domain.ErrRevisionRequest
	}
	return n, nil
}

func handleResolveRevision(r *http.Request, s *revisions.Service, q url.Values) (proto.Message, error) {
	req := &combinev1.ResolveRevisionRequest{Repo: revisionRepo(r), Ref: q.Get("ref")}
	repo, rev, err := s.Resolve(r.Context(), req.GetRepo(), req.GetRef())
	if err != nil {
		return nil, err
	}
	return &combinev1.ResolveRevisionResponse{RepoId: repoID(repo), Repo: repo.Name, Ref: rev.Ref, CommitSha: rev.Commit, TreeSha: rev.Tree}, nil
}

func handleListRevisionTree(r *http.Request, s *revisions.Service, q url.Values) (proto.Message, error) {
	path, raw, err := revisionPath(q)
	if err != nil {
		return nil, err
	}
	limit, err := revisionNumber(q, "limit", 32)
	if err != nil {
		return nil, err
	}
	req := &combinev1.ListRevisionTreeRequest{
		Repo: revisionRepo(r), RepoId: q.Get("repo_id"), CommitSha: mux.Vars(r)["commit_sha"],
		Path: path, PathBytes: raw, Limit: int32(limit), PageToken: q.Get("page_token"), //nolint:gosec // it has 32 bits
	}
	dir := exactPath(req)
	page, err := s.List(r.Context(), revisions.Pin{Repo: req.GetRepo(), RepoID: req.GetRepoId(), Commit: req.GetCommitSha()}, dir, int(req.GetLimit()), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	out := &combinev1.ListRevisionTreeResponse{
		RepoId: req.GetRepoId(), CommitSha: req.GetCommitSha(), TreeSha: page.Tree, Path: displayName(dir), PathBytes: []byte(dir),
		NextPageToken: page.Next, Truncated: page.Truncated, Entries: make([]*combinev1.RevisionTreeEntry, len(page.Entries)),
	}
	for i, e := range page.Entries {
		out.Entries[i] = revisionEntry(dir, e)
	}
	return out, nil
}

func revisionEntry(dir string, e domain.RevisionTreeEntry) *combinev1.RevisionTreeEntry {
	path := e.Name
	if dir != "" {
		path = dir + "/" + path
	}
	out := &combinev1.RevisionTreeEntry{
		Path: displayName(path), Name: displayName(e.Name), PathBytes: []byte(path), NameBytes: []byte(e.Name), Mode: e.Mode.String(), Oid: e.ID,
	}
	switch {
	case e.Mode == domain.GitModeDirectory:
		out.Kind = combinev1.RevisionTreeEntryKind_REVISION_TREE_ENTRY_KIND_DIRECTORY
	case e.Mode == domain.GitModeSubmodule:
		out.Kind = combinev1.RevisionTreeEntryKind_REVISION_TREE_ENTRY_KIND_SUBMODULE
	case e.Mode == domain.GitModeSymlink:
		out.Kind, out.SizeBytes = combinev1.RevisionTreeEntryKind_REVISION_TREE_ENTRY_KIND_SYMLINK, &e.Size
	case e.Mode.Regular() && e.Mode&0o111 != 0:
		out.Kind, out.SizeBytes = combinev1.RevisionTreeEntryKind_REVISION_TREE_ENTRY_KIND_EXECUTABLE, &e.Size
	case e.Mode.Regular():
		out.Kind, out.SizeBytes = combinev1.RevisionTreeEntryKind_REVISION_TREE_ENTRY_KIND_FILE, &e.Size
	}
	return out
}

// displayName returns the bytes of a name as text. Two names can look alike.
func displayName(name string) string { return strings.ToValidUTF8(name, "\uFFFD") }

func handleReadRevisionFile(r *http.Request, s *revisions.Service, q url.Values) (proto.Message, error) {
	path, raw, err := revisionPath(q)
	if err != nil {
		return nil, err
	}
	offset, err := revisionNumber(q, "offset_bytes", 64)
	if err != nil {
		return nil, err
	}
	maxBytes, err := revisionNumber(q, "max_bytes", 32)
	if err != nil {
		return nil, err
	}
	req := &combinev1.ReadRevisionFileRequest{
		Repo: revisionRepo(r), RepoId: q.Get("repo_id"), CommitSha: mux.Vars(r)["commit_sha"],
		Path: path, PathBytes: raw, OffsetBytes: offset, MaxBytes: int32(maxBytes), //nolint:gosec // it has 32 bits
	}
	name := exactPath(req)
	file, err := s.Read(r.Context(), revisions.Pin{Repo: req.GetRepo(), RepoID: req.GetRepoId(), Commit: req.GetCommitSha()}, name, req.GetOffsetBytes(), int(req.GetMaxBytes()))
	if err != nil {
		return nil, err
	}
	return &combinev1.ReadRevisionFileResponse{
		RepoId: req.GetRepoId(), CommitSha: req.GetCommitSha(), Path: displayName(name), PathBytes: []byte(name), BlobOid: file.ID,
		TotalSizeBytes: file.Size, OffsetBytes: offset, Content: file.Content, Eof: offset+int64(len(file.Content)) == file.Size, IsBinary: file.Binary,
	}, nil
}

func handleSearchRevision(r *http.Request, s *revisions.Service, q url.Values) (proto.Message, error) {
	limit, err := revisionNumber(q, "limit", 32)
	if err != nil {
		return nil, err
	}
	search := domain.RevisionSearch{Query: q.Get("query"), PathPrefix: q.Get("path_prefix")}
	switch q.Get("case_sensitive") {
	case "", "false":
	case "true":
		search.CaseSensitive = true
	default:
		return nil, domain.ErrRevisionRequest
	}
	pin := revisions.Pin{Repo: revisionRepo(r), RepoID: q.Get("repo_id"), Commit: mux.Vars(r)["commit_sha"]}
	page, err := s.Search(r.Context(), pin, search, int(limit), q.Get("page_token"))
	if err != nil {
		return nil, err
	}
	out := &combinev1.SearchRevisionResponse{
		RepoId: pin.RepoID, CommitSha: pin.Commit, NextPageToken: page.Next, Truncated: page.Truncated,
		Matches: make([]*combinev1.RevisionSearchMatch, len(page.Matches)),
	}
	for i, m := range page.Matches {
		out.Matches[i] = &combinev1.RevisionSearchMatch{
			Path: displayName(m.Path), PathBytes: []byte(m.Path), LineNumber: int32(m.Line), Line: m.Text, //nolint:gosec // files are small
		}
	}
	return out, nil
}

// revisionRefusals has one fixed text per code, so that no answer tells more than its code.
var revisionRefusals = []struct {
	err        error
	status     int
	code, text string
}{
	{domain.ErrUnauthorized, http.StatusUnauthorized, "unauthenticated", "sign in first"},
	{domain.ErrRevisionRequest, http.StatusBadRequest, "invalid_request", "invalid request"},
	{domain.ErrRepoNotFound, http.StatusNotFound, "not_found", "repository not found"},
	{domain.ErrRevisionForbidden, http.StatusForbidden, "forbidden", "forbidden"},
	{domain.ErrRevisionNotExist, http.StatusNotFound, "revision_not_found", "revision not found"},
	{domain.ErrFileNotFound, http.StatusNotFound, "path_not_found", "path not found"},
	{domain.ErrNotDirectory, http.StatusBadRequest, "not_a_directory", "path is not a directory"},
	{domain.ErrNotBlob, http.StatusBadRequest, "not_a_file", "path is not a regular file"},
	{domain.ErrRevisionLimit, http.StatusRequestEntityTooLarge, "limit_exceeded", "over a limit on work"},
	{context.DeadlineExceeded, http.StatusGatewayTimeout, "timeout", "request timed out"},
	{context.Canceled, http.StatusGatewayTimeout, "timeout", "request timed out"},
}

func refuseRevisionRead(w http.ResponseWriter, r *http.Request, err error) {
	for _, known := range revisionRefusals {
		if errors.Is(err, known.err) {
			answerRevisionRead(w, r, known.status, &combinev1.ApiError{Code: known.code, Error: known.text})
			return
		}
	}
	log.FromContext(r.Context()).Error("revision read failed", "err", err)
	answerRevisionRead(w, r, http.StatusInternalServerError, &combinev1.ApiError{Code: "internal", Error: "git request failed"})
}

func answerRevisionRead(w http.ResponseWriter, r *http.Request, status int, m proto.Message) {
	w.Header().Set("Cache-Control", "private, no-store")
	body, err := wire.Marshal(m)
	if err != nil {
		writeEncodeError(w, r, err)
		return
	}
	writeJSONBody(w, status, body)
}
