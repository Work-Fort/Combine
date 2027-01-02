// Package revisions lets callers read and search the directories and files of one exact
// commit. The rules are in workfort/combine/v1/revision_read.proto.
package revisions

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	defaultTimeout = 30 * time.Second
	// The cache holds at most cachedReads * maxCachedBytes.
	cachedReads    = 64
	maxCachedBytes = 256 << 10
)

// Access is what the rules say now about a caller and one repository.
type Access struct {
	// Read is whether the caller has repo:read.
	Read bool
	// See is whether the caller may know that the repository exists.
	See bool
}

// Authorizer decides about the caller of ctx. The service asks it anew for every call and
// never keeps an answer. An error refuses the call.
type Authorizer func(ctx context.Context, repo string) (Access, error)

// Repos finds repositories by name. It must not answer from a cache, because the ID is what
// tells a repository from an earlier one with its name.
type Repos interface {
	GetRepoByName(ctx context.Context, name string) (*domain.Repo, error)
}

// Config is what a Service needs.
type Config struct {
	Repos     Repos
	Git       domain.RevisionReader
	Authorize Authorizer
	Limits    domain.RevisionLimits
	// Timeout bounds one call. The default is 30 seconds.
	Timeout time.Duration
}

// Service reads revisions for callers.
type Service struct {
	cfg Config
	// cache has what commits contain, which never changes. It says nothing about access:
	// it is only asked after open.
	cache *lru.Cache[readKey, any]
}

// readKey identifies a part of a commit.
type readKey struct {
	repo         int64
	commit, path string
	file         bool
	start        int64
	size         int
}

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTimeout
	}
	cache, _ := lru.New[readKey, any](cachedReads) // only fails for a size below 1
	return &Service{cfg: cfg, cache: cache}
}

type contextKey struct{}

// WithContext returns ctx with a Service.
func WithContext(ctx context.Context, s *Service) context.Context {
	return context.WithValue(ctx, contextKey{}, s)
}

// FromContext returns the Service in ctx, or nil.
func FromContext(ctx context.Context) *Service {
	s, _ := ctx.Value(contextKey{}).(*Service)
	return s
}

// Pin is an immutable revision: the ID of a repository, which its name can't replace, and a
// commit.
type Pin struct {
	Repo, RepoID, Commit string
}

// find returns the repository if the caller may read it. With an ID, it must have that one.
func (s *Service) find(ctx context.Context, name, id string) (*domain.Repo, error) {
	access, err := s.cfg.Authorize(ctx, name)
	if err != nil {
		return nil, err
	}
	if !access.Read && !access.See {
		return nil, domain.ErrRepoNotFound
	}
	repo, err := s.cfg.Repos.GetRepoByName(ctx, name)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrRepoNotFound
	}
	if err != nil {
		return nil, err
	}
	if id != "" && strconv.FormatInt(repo.ID, 10) != id {
		return nil, domain.ErrRepoNotFound
	}
	if !access.Read {
		return nil, domain.ErrRevisionForbidden
	}
	return repo, nil
}

// open checks the access to a pinned revision. Every read starts with it, also one with a
// page token or in the cache.
func (s *Service) open(ctx context.Context, p Pin) (*domain.Repo, error) {
	if p.RepoID == "" || !domain.ValidCommitID(p.Commit) {
		return nil, domain.ErrRevisionRequest
	}
	repo, err := s.find(ctx, p.Repo, p.RepoID)
	if err != nil {
		return nil, err
	}
	return repo, s.cfg.Git.CheckReachable(ctx, repo.Name, p.Commit)
}

// stillIs makes sure that the name meant the same repository while Git read it: Git only
// knows names, and another repository can take one at any time.
func (s *Service) stillIs(ctx context.Context, repo *domain.Repo) error {
	now, err := s.cfg.Repos.GetRepoByName(ctx, repo.Name)
	if errors.Is(err, domain.ErrNotFound) || err == nil && now.ID != repo.ID {
		return domain.ErrRepoNotFound
	}
	return err
}

// Resolve returns the revision that ref names now. ref is a commit ID, the name of a
// branch or tag, or empty for the default branch.
func (s *Service) Resolve(ctx context.Context, name, ref string) (*domain.Repo, domain.Revision, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	byID := domain.ValidCommitID(ref)
	if ref != "" && !byID {
		if _, err := domain.RevisionRefs(ref); err != nil {
			return nil, domain.Revision{}, err
		}
	}
	repo, err := s.find(ctx, name, "")
	if err != nil {
		return nil, domain.Revision{}, err
	}
	var rev domain.Revision
	if byID {
		if err = s.cfg.Git.CheckReachable(ctx, repo.Name, ref); err == nil {
			rev, err = s.cfg.Git.Revision(ctx, repo.Name, ref)
		}
	} else {
		rev, err = s.cfg.Git.ResolveRef(ctx, repo.Name, ref)
	}
	if err == nil {
		err = s.stillIs(ctx, repo)
	}
	if err != nil {
		return nil, domain.Revision{}, err
	}
	return repo, rev, nil
}

// TreePage is one page of a directory. Do not change it: others may get the same one.
type TreePage struct {
	*domain.RevisionTreePage
	// Next is the token of the next page, or "".
	Next string
}

// List returns a page of a directory, which is empty for the top one. limit may be 0.
func (s *Service) List(ctx context.Context, p Pin, dir string, limit int, token string) (*TreePage, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if limit < 0 || dir != "" && !domain.ValidRevisionPath([]byte(dir)) {
		return nil, domain.ErrRevisionRequest
	}
	repo, err := s.open(ctx, p)
	if err != nil {
		return nil, err
	}
	skip := 0
	if token != "" {
		if skip, err = readToken(token, p, dir); err != nil {
			return nil, err
		}
	}
	n := domain.RevisionPageSize(limit)
	page, err := cached(ctx, s, repo, readKey{repo: repo.ID, commit: p.Commit, path: dir, start: int64(skip), size: n}, func() (*domain.RevisionTreePage, int, error) {
		page, err := s.cfg.Git.ReadTree(ctx, repo.Name, p.Commit, dir, skip, n, s.cfg.Limits)
		if err != nil {
			return nil, 0, err
		}
		size := 0
		for _, e := range page.Entries {
			size += len(e.Name) + 128 // the rest of an entry
		}
		return page, size, nil
	})
	if err != nil {
		return nil, err
	}
	out := &TreePage{RevisionTreePage: page}
	if page.More {
		out.Next = newToken(p, dir, skip+len(page.Entries))
	}
	return out, nil
}

// Read returns a window of a regular file. maxBytes may be 0. Do not change the result:
// others may get the same one.
func (s *Service) Read(ctx context.Context, p Pin, path string, offset int64, maxBytes int) (*domain.RevisionFileWindow, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if offset < 0 || maxBytes < 0 || !domain.ValidRevisionPath([]byte(path)) {
		return nil, domain.ErrRevisionRequest
	}
	repo, err := s.open(ctx, p)
	if err != nil {
		return nil, err
	}
	return cached(ctx, s, repo, readKey{repo: repo.ID, commit: p.Commit, path: path, file: true, start: offset, size: maxBytes}, func() (*domain.RevisionFileWindow, int, error) {
		w, err := s.cfg.Git.ReadFile(ctx, repo.Name, p.Commit, path, offset, maxBytes, s.cfg.Limits)
		if err != nil {
			return nil, 0, err
		}
		return w, len(w.Content), nil
	})
}

// Download calls send once with a whole regular file, after all checks. The timeout only
// bounds the time until then: how long send takes depends on the caller's connection, so
// send must bound that itself.
func (s *Service) Download(ctx context.Context, p Pin, path string, send func(domain.RevisionFile) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(s.cfg.Timeout, cancel)
	defer timer.Stop()
	if !domain.ValidRevisionPath([]byte(path)) {
		return domain.ErrRevisionRequest
	}
	repo, err := s.open(ctx, p)
	if err != nil {
		return err
	}
	return s.cfg.Git.StreamFile(ctx, repo.Name, p.Commit, path, s.cfg.Limits, func(f domain.RevisionFile) error {
		// Git has found the file, and nothing of it was sent yet.
		if err := s.stillIs(ctx, repo); err != nil {
			return err
		}
		if !timer.Stop() {
			return context.DeadlineExceeded
		}
		return send(f)
	})
}

// SearchPage is one page of the matches of a search.
type SearchPage struct {
	*domain.RevisionSearchPage
	// Next is the token of the next page, or "".
	Next string
}

// Search returns a page of the lines that have a text. limit may be 0. Nothing of it is
// cached.
func (s *Service) Search(ctx context.Context, p Pin, q domain.RevisionSearch, limit int, token string) (*SearchPage, error) {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if limit < 0 || !q.Valid() {
		return nil, domain.ErrRevisionRequest
	}
	repo, err := s.open(ctx, p)
	if err != nil {
		return nil, err
	}
	var after domain.RevisionCursor
	if token != "" {
		if after, err = readSearchToken(token, p, q); err != nil {
			return nil, err
		}
	}
	page, err := s.cfg.Git.Search(ctx, repo.Name, p.Commit, q, after, domain.RevisionPageSize(limit), s.cfg.Limits)
	if err != nil {
		return nil, err
	}
	if err := s.stillIs(ctx, repo); err != nil {
		return nil, err
	}
	out := &SearchPage{RevisionSearchPage: page}
	if page.Next != nil {
		out.Next = newSearchToken(p, q, *page.Next)
	}
	return out, nil
}

// cached returns what the cache has for key, or what read returns with its size. The caller
// has checked the access.
func cached[T any](ctx context.Context, s *Service, repo *domain.Repo, key readKey, read func() (T, int, error)) (T, error) {
	var none T
	kept, _ := s.cache.Get(key)
	v, hit := kept.(T)
	size := 0
	if !hit {
		var err error
		if v, size, err = read(); err != nil {
			return none, err
		}
	}
	// Before it is kept under the ID of this repository.
	if err := s.stillIs(ctx, repo); err != nil {
		return none, err
	}
	if !hit && size+len(key.path) <= maxCachedBytes {
		s.cache.Add(key, v)
	}
	return v, nil
}

// A page token is a digest of what it is for and of a place, and that place. The digest finds
// tokens of other listings and searches, and changed ones. It isn't a secret: a token gives no
// access, and whoever makes one up only skips entries. So tokens survive a restart.
const tokenDigest = 16

// sealToken returns the token of a place. what says what the token is for.
func sealToken(place string, what ...string) string {
	h := sha256.New()
	for _, part := range append(what, place) {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return base64.RawURLEncoding.EncodeToString(append(h.Sum(nil)[:tokenDigest], place...))
}

// openToken returns the place of a token that sealToken made for the same.
func openToken(token string, what ...string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) <= tokenDigest {
		return "", domain.ErrRevisionRequest
	}
	place := string(raw[tokenDigest:])
	if sealToken(place, what...) != token {
		return "", domain.ErrRevisionRequest
	}
	return place, nil
}

// The place in a directory is the number of entries before the page.
func treeToken(p Pin, dir string) []string {
	return []string{"combine revision tree 1", p.RepoID, p.Commit, dir}
}

func newToken(p Pin, dir string, after int) string {
	return sealToken(strconv.Itoa(after), treeToken(p, dir)...)
}

func readToken(token string, p Pin, dir string) (int, error) {
	place, err := openToken(token, treeToken(p, dir)...)
	if err != nil {
		return 0, err
	}
	after, err := strconv.Atoi(place)
	if err != nil || after <= 0 {
		return 0, domain.ErrRevisionRequest
	}
	return after, nil
}

// The place in a search is a line and a path, such as 12:docs/a.
func searchToken(p Pin, q domain.RevisionSearch) []string {
	return []string{"combine revision search 1", p.RepoID, p.Commit, q.Query, q.PathPrefix, strconv.FormatBool(q.CaseSensitive)}
}

func newSearchToken(p Pin, q domain.RevisionSearch, after domain.RevisionCursor) string {
	return sealToken(strconv.Itoa(after.Line)+":"+after.Path, searchToken(p, q)...)
}

func readSearchToken(token string, p Pin, q domain.RevisionSearch) (domain.RevisionCursor, error) {
	place, err := openToken(token, searchToken(p, q)...)
	if err != nil {
		return domain.RevisionCursor{}, err
	}
	number, path, _ := strings.Cut(place, ":")
	line, err := strconv.Atoi(number)
	if err != nil || line < 0 || !domain.ValidRevisionPath([]byte(path)) {
		return domain.RevisionCursor{}, domain.ErrRevisionRequest
	}
	return domain.RevisionCursor{Path: path, Line: line}, nil
}
