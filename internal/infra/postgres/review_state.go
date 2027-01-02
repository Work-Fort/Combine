package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Work-Fort/Combine/internal/domain"
)

func getSavedReviewState(ctx context.Context, q querier, prID int64, identityID string) (*domain.SavedReviewState, error) {
	st := &domain.SavedReviewState{PRID: prID, IdentityID: identityID}
	var viewed, drafts string
	err := q.QueryRowContext(ctx,
		`SELECT head_sha, viewed_files, drafts FROM pull_request_review_states
		 WHERE pull_request_id = $1 AND identity_id = $2`, prID, identityID,
	).Scan(&st.HeadSHA, &viewed, &drafts)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(viewed), &st.ViewedFiles); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(drafts), &st.Drafts); err != nil {
		return nil, err
	}
	return st, nil
}

func putSavedReviewState(ctx context.Context, q querier, st *domain.SavedReviewState) error {
	// Never null, which a nil slice would be.
	viewed, err := json.Marshal(append([]string{}, st.ViewedFiles...))
	if err != nil {
		return err
	}
	drafts, err := json.Marshal(append([]domain.ReviewDraft{}, st.Drafts...))
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx,
		`INSERT INTO pull_request_review_states (pull_request_id, identity_id, head_sha, viewed_files, drafts)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (pull_request_id, identity_id) DO UPDATE SET
		   head_sha = excluded.head_sha, viewed_files = excluded.viewed_files,
		   drafts = excluded.drafts, updated_at = CURRENT_TIMESTAMP`,
		st.PRID, st.IdentityID, st.HeadSHA, string(viewed), string(drafts))
	return err
}

func clearReviewDrafts(ctx context.Context, q querier, prID int64, identityID string) error {
	_, err := q.ExecContext(ctx,
		`UPDATE pull_request_review_states SET drafts = '[]', updated_at = CURRENT_TIMESTAMP
		 WHERE pull_request_id = $1 AND identity_id = $2`, prID, identityID)
	return err
}

func (s *Store) GetSavedReviewState(ctx context.Context, prID int64, identityID string) (*domain.SavedReviewState, error) {
	return getSavedReviewState(ctx, s.q(), prID, identityID)
}

func (s *Store) PutSavedReviewState(ctx context.Context, state *domain.SavedReviewState) error {
	return putSavedReviewState(ctx, s.q(), state)
}

func (s *Store) ClearReviewDrafts(ctx context.Context, prID int64, identityID string) error {
	return clearReviewDrafts(ctx, s.q(), prID, identityID)
}

func (ts *txStore) GetSavedReviewState(ctx context.Context, prID int64, identityID string) (*domain.SavedReviewState, error) {
	return getSavedReviewState(ctx, ts.q(), prID, identityID)
}

func (ts *txStore) PutSavedReviewState(ctx context.Context, state *domain.SavedReviewState) error {
	return putSavedReviewState(ctx, ts.q(), state)
}

func (ts *txStore) ClearReviewDrafts(ctx context.Context, prID int64, identityID string) error {
	return clearReviewDrafts(ctx, ts.q(), prID, identityID)
}
