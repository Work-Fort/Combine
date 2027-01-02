package git

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Search implements domain.RevisionReader.
func (g Revisions) Search(ctx context.Context, repo, commit string, q domain.RevisionSearch, after domain.RevisionCursor, n int, lim domain.RevisionLimits) (page *domain.RevisionSearchPage, err error) {
	err = g.read(ctx, repo, func(o revisionObjects) error {
		page, err = domain.SearchRevision(o, commit, q, after, n, lim)
		return err
	})
	return page, err
}
