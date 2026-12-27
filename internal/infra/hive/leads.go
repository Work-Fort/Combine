package hive

import (
	"context"
	"errors"
	"fmt"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Leads asks Hive who the Leads of projects are. It implements
// domain.ProjectLeadDirectory.
type Leads struct {
	client *Client
	store  domain.TeamDirectoryStore
	err    error
}

// NewLeads returns the Leads of the Hive at cfg. store has the copy of the
// directory that Hive may confirm. If cfg is invalid, nobody can be asked: every
// answer is domain.ErrProjectLeadsUnavailable.
func NewLeads(cfg Config, store domain.TeamDirectoryStore) *Leads {
	client, err := NewClient(cfg)
	return &Leads{client: client, store: store, err: err}
}

// CurrentProjectLeads implements domain.ProjectLeadDirectory. The stored copy
// counts only if Hive answers 304 to its ETag now. It stores nothing: that is up
// to the Syncer.
func (l *Leads) CurrentProjectLeads(ctx context.Context) (domain.ProjectLeads, error) {
	teams, err := l.current(ctx)
	if err != nil {
		// The cause may name Hive's address, so callers only see the sentinel.
		log.Warn("cannot check the Leads of projects with Hive", "err", err)
		return domain.ProjectLeads{}, domain.ErrProjectLeadsUnavailable
	}
	return domain.NewProjectLeads(teams), nil
}

func (l *Leads) current(ctx context.Context) ([]domain.Team, error) {
	if l.err != nil {
		return nil, l.err
	}
	// The ETag and the teams come from one row, so they belong together.
	stored, err := l.store.GetTeamDirectory(ctx)
	if err != nil && !errors.Is(err, domain.ErrInvalidTeamDirectory) {
		return nil, fmt.Errorf("read the stored directory: %w", err)
	}
	var etag string
	if err == nil && !stored.CheckedAt.IsZero() && !incomplete(stored.Teams) {
		etag = stored.ETag
	}
	dir, err := l.client.fetch(ctx, etag)
	if err != nil {
		return nil, err
	}
	if dir == nil {
		return stored.Teams, nil
	}
	return dir.teams, nil
}
