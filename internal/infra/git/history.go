package git

import (
	"errors"

	"github.com/aymanbagabas/git-module"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.GitHistory = (*Repositories)(nil)

// HeadBranch implements domain.GitHistory.
func (s *Repositories) HeadBranch(repo string) (string, error) {
	r, err := Open(s.Path(repo))
	if err != nil {
		return "", err
	}
	ref, err := r.HEAD()
	if errors.Is(err, domain.ErrReferenceNotExist) {
		return "", nil // an empty repository
	}
	if err != nil {
		return "", err
	}
	return ref.Name().Short(), nil
}

// LastCommits implements domain.GitHistory.
func (s *Repositories) LastCommits(repo, rev string, limit int) ([]domain.Commit, error) {
	r, err := Open(s.Path(repo))
	if err != nil {
		return nil, err
	}
	commits, err := r.Log(rev, git.LogOptions{MaxCount: limit})
	if err != nil {
		return nil, err
	}
	out := make([]domain.Commit, len(commits))
	for i, c := range commits {
		out[i] = domain.Commit{
			ID: c.ID.String(), Title: c.Summary(), Message: c.Message,
			Author:    signature(c.Author),
			Committer: signature(c.Committer),
		}
	}
	return out, nil
}

func signature(s *git.Signature) domain.Signature {
	return domain.Signature{Name: s.Name, Email: s.Email, When: s.When}
}
