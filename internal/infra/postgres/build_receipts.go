package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.BuildReceiptStore = provisioning{}

// added reports whether an INSERT ... ON CONFLICT DO NOTHING added its row.
func added(res sql.Result, err error, what string) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("add %s: %w", what, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// AddBuildDispatch implements domain.BuildReceiptStore.
func (p provisioning) AddBuildDispatch(ctx context.Context, d *domain.BuildDispatch) (bool, error) {
	attempts, err := json.Marshal(d.Attempts)
	if err != nil {
		return false, err
	}
	res, err := p.Q.ExecContext(ctx, `INSERT INTO build_dispatches (repo_id, build_job_id, output_key, nexus_authority, attempts, commit_sha,
			workflow_ref, workflow_revision, builder_identity, factory_id, namespace_id, image_repo_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (repo_id, build_job_id, output_key) DO NOTHING`,
		d.RepoID, d.BuildJobID, d.OutputKey, d.NexusAuthority, string(attempts), d.CommitSHA,
		d.WorkflowRef, d.WorkflowRevision, d.BuilderIdentity, d.Target.FactoryID, d.Target.NamespaceID, d.Target.ImageRepoID, provisioningMillis(d.CreatedAt))
	return added(res, err, "build record")
}

// GetBuildDispatch implements domain.BuildReceiptStore.
func (p provisioning) GetBuildDispatch(ctx context.Context, repoID int64, jobID, outputKey string) (*domain.BuildDispatch, error) {
	var d domain.BuildDispatch
	var attempts string
	var created int64
	err := p.Q.QueryRowContext(ctx, `SELECT repo_id, build_job_id, output_key, nexus_authority, attempts, commit_sha,
			workflow_ref, workflow_revision, builder_identity, factory_id, namespace_id, image_repo_id, created_at
		FROM build_dispatches WHERE repo_id = $1 AND build_job_id = $2 AND output_key = $3`, repoID, jobID, outputKey).
		Scan(&d.RepoID, &d.BuildJobID, &d.OutputKey, &d.NexusAuthority, &attempts, &d.CommitSHA,
			&d.WorkflowRef, &d.WorkflowRevision, &d.BuilderIdentity, &d.Target.FactoryID, &d.Target.NamespaceID, &d.Target.ImageRepoID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(attempts), &d.Attempts)
	}
	if err != nil {
		return nil, fmt.Errorf("read build record: %w", err)
	}
	d.CreatedAt = fromMillis(created)
	return &d, nil
}

// ListImageTargets implements domain.BuildReceiptStore.
func (p provisioning) ListImageTargets(ctx context.Context, repoID int64) ([]domain.ImageTarget, error) {
	rows, err := p.Q.QueryContext(ctx, `SELECT DISTINCT factory_id, namespace_id, image_repo_id FROM build_dispatches
		WHERE repo_id = $1 ORDER BY factory_id, namespace_id, image_repo_id`, repoID)
	if err != nil {
		return nil, fmt.Errorf("list image repositories: %w", err)
	}
	defer rows.Close() //nolint: errcheck
	var out []domain.ImageTarget
	for rows.Next() {
		var t domain.ImageTarget
		if err := rows.Scan(&t.FactoryID, &t.NamespaceID, &t.ImageRepoID); err != nil {
			return nil, fmt.Errorf("list image repositories: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

const buildReceiptColumns = `id, repo_id, build_job_id, attempt, output_key, commit_sha, workflow_ref, workflow_revision, builder_identity,
	factory_id, namespace_id, image_repo_id, digest, media_type, verified_at`

// AddBuildReceipt implements domain.BuildReceiptStore.
func (p provisioning) AddBuildReceipt(ctx context.Context, r *domain.BuildReceipt) (bool, error) {
	res, err := p.Q.ExecContext(ctx, `INSERT INTO build_receipts (`+buildReceiptColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (repo_id, build_job_id, attempt, output_key) DO NOTHING`,
		r.ID, r.RepoID, r.BuildJobID, r.Attempt, r.OutputKey, r.CommitSHA, r.WorkflowRef, r.WorkflowRevision, r.BuilderIdentity,
		r.Target.FactoryID, r.Target.NamespaceID, r.Target.ImageRepoID, r.Digest, r.MediaType, provisioningMillis(r.VerifiedAt))
	return added(res, err, "build receipt")
}

func scanBuildReceipt(row interface{ Scan(...any) error }) (*domain.BuildReceipt, error) {
	var r domain.BuildReceipt
	var verified int64
	err := row.Scan(&r.ID, &r.RepoID, &r.BuildJobID, &r.Attempt, &r.OutputKey, &r.CommitSHA, &r.WorkflowRef, &r.WorkflowRevision, &r.BuilderIdentity,
		&r.Target.FactoryID, &r.Target.NamespaceID, &r.Target.ImageRepoID, &r.Digest, &r.MediaType, &verified)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read build receipt: %w", err)
	}
	r.VerifiedAt = fromMillis(verified)
	return &r, nil
}

// GetBuildReceipt implements domain.BuildReceiptStore.
func (p provisioning) GetBuildReceipt(ctx context.Context, repoID int64, id string) (*domain.BuildReceipt, error) {
	return scanBuildReceipt(p.Q.QueryRowContext(ctx, `SELECT `+buildReceiptColumns+` FROM build_receipts WHERE repo_id = $1 AND id = $2`, repoID, id))
}

// FindBuildReceipt implements domain.BuildReceiptStore.
func (p provisioning) FindBuildReceipt(ctx context.Context, repoID int64, jobID string, attempt int32, outputKey string) (*domain.BuildReceipt, error) {
	return scanBuildReceipt(p.Q.QueryRowContext(ctx, `SELECT `+buildReceiptColumns+` FROM build_receipts
		WHERE repo_id = $1 AND build_job_id = $2 AND attempt = $3 AND output_key = $4`, repoID, jobID, attempt, outputKey))
}

// ListBuildReceipts implements domain.BuildReceiptStore.
func (p provisioning) ListBuildReceipts(ctx context.Context, q domain.BuildReceiptQuery) ([]*domain.BuildReceipt, error) {
	if len(q.Targets) == 0 {
		return nil, nil
	}
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	where := `repo_id = ` + arg(q.RepoID)
	if q.CommitSHA != "" {
		where += ` AND commit_sha = ` + arg(q.CommitSHA)
	}
	targets := make([]string, len(q.Targets))
	for i, t := range q.Targets {
		targets[i] = `(factory_id = ` + arg(t.FactoryID) + ` AND namespace_id = ` + arg(t.NamespaceID) + ` AND image_repo_id = ` + arg(t.ImageRepoID) + `)`
	}
	where += ` AND (` + strings.Join(targets, ` OR `) + `)`
	if q.After != nil {
		at := provisioningMillis(q.After.VerifiedAt)
		where += ` AND (verified_at < ` + arg(at) + ` OR verified_at = ` + arg(at) + ` AND id > ` + arg(q.After.ID) + `)`
	}
	query := `SELECT ` + buildReceiptColumns + ` FROM build_receipts WHERE ` + where + ` ORDER BY verified_at DESC, id LIMIT ` + arg(q.Limit)
	rows, err := p.Q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list build receipts: %w", err)
	}
	defer rows.Close() //nolint: errcheck
	var out []*domain.BuildReceipt
	for rows.Next() {
		r, err := scanBuildReceipt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddBuildReceiptCall implements domain.BuildReceiptStore.
func (p provisioning) AddBuildReceiptCall(ctx context.Context, c domain.BuildReceiptCall) (bool, error) {
	res, err := p.Q.ExecContext(ctx, `INSERT INTO build_receipt_calls (caller_id, repo_id, idempotency_key, build_job_id, attempt, output_key, created, receipt_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (caller_id, repo_id, idempotency_key) DO NOTHING`,
		c.CallerID, c.RepoID, c.Key, c.BuildJobID, c.Attempt, c.OutputKey, c.Created, c.ReceiptID)
	return added(res, err, "build receipt call")
}

// GetBuildReceiptCall implements domain.BuildReceiptStore.
func (p provisioning) GetBuildReceiptCall(ctx context.Context, callerID string, repoID int64, key string) (*domain.BuildReceiptCall, error) {
	c := domain.BuildReceiptCall{CallerID: callerID, RepoID: repoID, Key: key}
	err := p.Q.QueryRowContext(ctx, `SELECT build_job_id, attempt, output_key, created, receipt_id FROM build_receipt_calls
		WHERE caller_id = $1 AND repo_id = $2 AND idempotency_key = $3`, callerID, repoID, key).
		Scan(&c.BuildJobID, &c.Attempt, &c.OutputKey, &c.Created, &c.ReceiptID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read build receipt call: %w", err)
	}
	return &c, nil
}
