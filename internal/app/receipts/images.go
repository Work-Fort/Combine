package receipts

import (
	"context"
	"errors"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The image repositories of a Git repository are those that its builds publish to. The
// caller sees the ones that they may read in Factory, and of the others not even that they
// exist.

// ImageRepositories returns the image repositories of a repository that the caller may see
// and that weren't deleted.
func (s *Service) ImageRepositories(ctx context.Context, by Caller, repoID int64) ([]*domain.ImageRepository, error) {
	targets, err := s.cfg.Store.ListImageTargets(ctx, repoID)
	if err != nil {
		return nil, err
	}
	if targets, err = s.readable(ctx, by, targets); err != nil {
		return nil, err
	}
	var out []*domain.ImageRepository
	for _, t := range targets {
		r, err := s.cfg.Factories.Repository(ctx, by.Factory, t)
		if errors.Is(err, domain.ErrNotFound) {
			continue // Deleted. Its receipts stay readable with access to the namespace.
		}
		if err != nil {
			return nil, &Error{Reason: AuthorizationUnavailable, cause: err}
		}
		out = append(out, r)
	}
	return out, nil
}

// ErrNoImageRepository is returned for an image repository that isn't there, that the Git
// repository doesn't publish to, or that the caller may not read.
var ErrNoImageRepository = errors.New("image repository not found")

// Images returns a page of the images in one of the ImageRepositories.
func (s *Service) Images(ctx context.Context, by Caller, repoID int64, factoryID, imageRepoID string, page Page) (*domain.ContainerImagePage, error) {
	limit, err := page.limit()
	if err != nil {
		return nil, err
	}
	all, err := s.cfg.Store.ListImageTargets(ctx, repoID)
	if err != nil {
		return nil, err
	}
	var targets []domain.ImageTarget
	for _, t := range all {
		if t.FactoryID == factoryID && t.ImageRepoID == imageRepoID {
			targets = append(targets, t)
		}
	}
	if targets, err = s.readable(ctx, by, targets); err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return nil, ErrNoImageRepository
	}
	out, err := s.cfg.Factories.Images(ctx, by.Factory, targets[0], limit, page.Token)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil, ErrNoImageRepository
	case errors.Is(err, domain.ErrPageToken):
		return nil, refuse(InvalidArgument, "page_token")
	case err != nil:
		return nil, &Error{Reason: AuthorizationUnavailable, cause: err}
	}
	return out, nil
}
