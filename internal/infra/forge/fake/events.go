package fake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Adapter gives out one Forge as the adapter of a provider. Its events are only those
// of single pull requests.
type Adapter struct{ Forge *Forge }

var _ domain.ForgeAdapter = Adapter{}

// NewForge implements domain.ForgeAdapter.
func (a Adapter) NewForge(domain.ForgeEnv) (domain.Forge, error) { return a.Forge, nil }

// NewEvents implements domain.ForgeAdapter.
func (a Adapter) NewEvents(env domain.ForgeEnv) (domain.ForgeEvents, error) {
	return events{f: a.Forge, env: env}, nil
}

type events struct {
	f   *Forge
	env domain.ForgeEnv
}

// Open implements domain.ForgeEvents.
func (e events) Open(ctx context.Context, repo domain.ForgeRepoRef) (domain.ForgeEventReader, error) {
	token := ""
	if e.env.Token != nil {
		var err error
		if token, err = e.env.Token(ctx, repo, "https://"+repo.Host); err != nil {
			return nil, err
		}
	}
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	st := e.f.repos[repo]
	if st == nil || token == "" && st.info.Visibility != domain.ForgePublic {
		return nil, &domain.ForgeRefusedError{Forge: Kind, Reason: domain.ForgeRefusedMissing}
	}
	e.f.readers[st.info.ID] = append(e.f.readers[st.info.ID], token)
	return reader{f: e.f, repo: repo}, nil
}

type reader struct {
	// The rest isn't supported.
	domain.ForgeEventReader
	f    *Forge
	repo domain.ForgeRepoRef
}

// Slowdown implements domain.ForgeEventReader.
func (reader) Slowdown() int { return 1 }

// idOf returns the ID of the repository with a name. Callers hold mu.
func (f *Forge) idOf(host, fullName string) string {
	for ref, st := range f.repos {
		if ref.Host == host && ref.Owner+"/"+ref.Name == fullName {
			return st.info.ID
		}
	}
	return ""
}

// GetPullRequest implements domain.ForgeEventReader.
func (r reader) GetPullRequest(ctx context.Context, number int64, v domain.ForgeValidator) (domain.ForgeEventList[domain.ForgeEventPR], error) {
	var out domain.ForgeEventList[domain.ForgeEventPR]
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	p, err := r.f.prState(ctx, r.repo)
	if err != nil {
		return out, err
	}
	pr := p.prs[int(number)]
	if pr == nil {
		return out, &domain.ForgeRefusedError{Forge: Kind, Reason: domain.ForgeRefusedMissing}
	}
	raw, err := json.Marshal(pr)
	if err != nil {
		return out, err
	}
	sum := sha256.Sum256(raw)
	out.Date = time.Now()
	out.Validator = domain.ForgeValidator{ETag: hex.EncodeToString(sum[:]), Request: fmt.Sprintf("%s#%d", r.repo, number)}
	if v == out.Validator {
		out.NotModified = true
		return out, nil
	}
	e := domain.ForgeEventPR{
		Number: number, Title: pr.Title, State: pr.State, URL: pr.URL, Author: pr.Author, AuthorAssociation: pr.AuthorAssociation,
		SourceBranch: pr.SourceBranch, HeadSHA: pr.HeadSHA, HeadRepo: pr.HeadRepo, HeadRepoID: r.f.idOf(r.repo.Host, pr.HeadRepo),
		TargetBranch: pr.TargetBranch, BaseRepo: r.repo.Owner + "/" + r.repo.Name, BaseRepoID: r.f.repos[r.repo].info.ID,
		MergeSHA: pr.MergeSHA, CreatedAt: pr.CreatedAt, UpdatedAt: pr.UpdatedAt, MergedAt: pr.MergedAt,
	}
	if pr.State == domain.ForgePRStateClosed {
		at := pr.UpdatedAt
		if pr.MergedAt != nil {
			at, e.MergedBy = *pr.MergedAt, "octocat"
		}
		e.ClosedAt = &at
	}
	out.Entries, out.FirstPage = []domain.ForgeEventPR{e}, 1
	return out, nil
}

// IssueClosedBy implements domain.ForgeEventReader.
func (reader) IssueClosedBy(context.Context, int64) (string, error) { return "octocat", nil }

// ListReviews implements domain.ForgeEventReader.
func (reader) ListReviews(context.Context, int64, int) ([]domain.ForgeEventReview, time.Time, error) {
	return nil, time.Now(), nil
}
