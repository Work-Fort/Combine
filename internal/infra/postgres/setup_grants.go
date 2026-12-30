package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// setupGrants implements domain.SetupGrantStore on a database or a transaction.
type setupGrants struct{ DB querier }

var _ domain.SetupGrantStore = setupGrants{}

func setupMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func setupTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// LockSetupGrants implements domain.SetupGrantStore.
func (r setupGrants) LockSetupGrants(ctx context.Context) (int64, error) {
	var revision int64
	// The update takes the lock, although it changes nothing.
	err := r.DB.QueryRowContext(ctx, `UPDATE setup_grant_state SET revision = revision WHERE id = 1 RETURNING revision`).Scan(&revision)
	if err != nil {
		return 0, fmt.Errorf("lock setup grants: %w", err)
	}
	return revision, nil
}

// SetSetupGrantRevision implements domain.SetupGrantStore.
func (r setupGrants) SetSetupGrantRevision(ctx context.Context, revision int64) error {
	return r.exec(ctx, "save the revision of setup grants", `UPDATE setup_grant_state SET revision = $1 WHERE id = 1`, revision)
}

func (r setupGrants) exec(ctx context.Context, what, query string, args ...any) error {
	if _, err := r.DB.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

const selectSetupGrantRules = `SELECT service_principal, operation, state, directory_epoch, opt_in_after_seq, cutoff_digest,
	observed_seq, observed_digest, suspension_reason, revision, updated_by, updated_by_name, updated_by_kind, updated_at,
	(SELECT COUNT(*) FROM setup_grants g WHERE g.service_principal = r.service_principal AND g.operation = r.operation AND g.state = 'active')
	FROM setup_grant_rules r`

type setupGrantRow interface{ Scan(dest ...any) error }

func scanSetupGrantRule(row setupGrantRow) (*domain.SetupGrantRule, error) {
	var (
		r                 domain.SetupGrantRule
		cutoff, seen, at  int64
		state, suspension string
	)
	if err := row.Scan(&r.ServicePrincipal, &r.Operation, &state, &r.Cutoff.Epoch, &cutoff, &r.Cutoff.Digest,
		&seen, &r.Observed.Digest, &suspension, &r.Revision, &r.UpdatedBy.Subject, &r.UpdatedBy.Username, &r.UpdatedBy.Kind, &at, &r.ActiveGrants); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: setup grant rule", domain.ErrNotFound)
		}
		return nil, fmt.Errorf("scan setup grant rule: %w", err)
	}
	r.State, r.Suspension, r.UpdatedAt = domain.SetupGrantRuleState(state), domain.SetupSuspension(suspension), setupTime(at)
	r.Cutoff.Seq, r.Observed.Seq, r.Observed.Epoch = uint64(cutoff), uint64(seen), r.Cutoff.Epoch
	return &r, nil
}

// ListSetupGrantRules implements domain.SetupGrantStore.
func (r setupGrants) ListSetupGrantRules(ctx context.Context) ([]*domain.SetupGrantRule, error) {
	rows, err := r.DB.QueryContext(ctx, selectSetupGrantRules+` ORDER BY service_principal, operation`)
	if err != nil {
		return nil, fmt.Errorf("list setup grant rules: %w", err)
	}
	defer rows.Close()
	var out []*domain.SetupGrantRule
	for rows.Next() {
		rule, err := scanSetupGrantRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}

// GetSetupGrantRule implements domain.SetupGrantStore.
func (r setupGrants) GetSetupGrantRule(ctx context.Context, service, operation string) (*domain.SetupGrantRule, error) {
	return scanSetupGrantRule(r.DB.QueryRowContext(ctx, selectSetupGrantRules+` WHERE service_principal = $1 AND operation = $2`, service, operation))
}

// SaveSetupGrantRule implements domain.SetupGrantStore.
func (r setupGrants) SaveSetupGrantRule(ctx context.Context, rule *domain.SetupGrantRule) error {
	return r.exec(ctx, "save setup grant rule", `INSERT INTO setup_grant_rules (service_principal, operation, state,
		directory_epoch, opt_in_after_seq, cutoff_digest, observed_seq, observed_digest, suspension_reason,
		revision, updated_by, updated_by_name, updated_by_kind, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (service_principal, operation) DO UPDATE SET state = excluded.state,
		directory_epoch = excluded.directory_epoch, opt_in_after_seq = excluded.opt_in_after_seq, cutoff_digest = excluded.cutoff_digest,
		observed_seq = excluded.observed_seq, observed_digest = excluded.observed_digest, suspension_reason = excluded.suspension_reason,
		revision = excluded.revision, updated_by = excluded.updated_by, updated_by_name = excluded.updated_by_name,
		updated_by_kind = excluded.updated_by_kind, updated_at = excluded.updated_at`,
		rule.ServicePrincipal, rule.Operation, string(rule.State), rule.Cutoff.Epoch, int64(rule.Cutoff.Seq), rule.Cutoff.Digest,
		int64(rule.Observed.Seq), rule.Observed.Digest, string(rule.Suspension),
		rule.Revision, rule.UpdatedBy.Subject, rule.UpdatedBy.Username, rule.UpdatedBy.Kind, setupMillis(rule.UpdatedAt))
}

const selectSetupGrants = `SELECT service_principal, operation, team_id, state, rule_revision, issued_at, revoked_at, revoked_by, revoked_by_name, revoked_by_kind FROM setup_grants`

func scanSetupGrant(row setupGrantRow) (*domain.SetupGrant, error) {
	var (
		g               domain.SetupGrant
		state           string
		issued, revoked int64
	)
	if err := row.Scan(&g.ServicePrincipal, &g.Operation, &g.TeamID, &state, &g.RuleRevision, &issued, &revoked,
		&g.RevokedBy.Subject, &g.RevokedBy.Username, &g.RevokedBy.Kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: setup grant", domain.ErrNotFound)
		}
		return nil, fmt.Errorf("scan setup grant: %w", err)
	}
	g.Revoked, g.IssuedAt, g.RevokedAt = state != "active", setupTime(issued), setupTime(revoked)
	return &g, nil
}

// GetSetupGrant implements domain.SetupGrantStore.
func (r setupGrants) GetSetupGrant(ctx context.Context, service, operation, teamID string) (*domain.SetupGrant, error) {
	return scanSetupGrant(r.DB.QueryRowContext(ctx, selectSetupGrants+` WHERE service_principal = $1 AND operation = $2 AND team_id = $3`, service, operation, teamID))
}

// CreateSetupGrant implements domain.SetupGrantStore.
func (r setupGrants) CreateSetupGrant(ctx context.Context, g *domain.SetupGrant) error {
	res, err := r.DB.ExecContext(ctx, `INSERT INTO setup_grants (service_principal, operation, team_id, state, rule_revision, issued_at,
		revoked_at, revoked_by, revoked_by_name, revoked_by_kind) VALUES ($1, $2, $3, 'active', $4, $5, 0, '', '', '')
		ON CONFLICT (service_principal, operation, team_id) DO NOTHING`,
		g.ServicePrincipal, g.Operation, g.TeamID, g.RuleRevision, setupMillis(g.IssuedAt))
	if err != nil {
		return fmt.Errorf("create setup grant: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("create setup grant: %w", err)
	}
	if n == 0 {
		return domain.ErrSetupGrantExists
	}
	return nil
}

// setupGrantsWhere returns the condition for f, whose arguments follow those in args.
func setupGrantsWhere(f domain.SetupGrantFilter, args []any) (string, []any) {
	conds := []string{"1 = 1"}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	in := func(column string, values []string) {
		if len(values) == 0 {
			return
		}
		marks := make([]string, len(values))
		for i, v := range values {
			marks[i] = arg(v)
		}
		conds = append(conds, column+" IN ("+strings.Join(marks, ", ")+")")
	}
	if f.ServicePrincipal != "" {
		in("service_principal", []string{f.ServicePrincipal})
	}
	in("operation", f.Operations)
	in("team_id", f.TeamIDs)
	if !f.IncludeRevoked {
		conds = append(conds, "state = 'active'")
	}
	if a := f.After; a != nil {
		conds = append(conds, fmt.Sprintf("(service_principal, operation, team_id) > (%s, %s, %s)", arg(a.ServicePrincipal), arg(a.Operation), arg(a.TeamID)))
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// ListSetupGrants implements domain.SetupGrantStore.
func (r setupGrants) ListSetupGrants(ctx context.Context, f domain.SetupGrantFilter) ([]*domain.SetupGrant, error) {
	cond, args := setupGrantsWhere(f, nil)
	query := selectSetupGrants + cond + ` ORDER BY service_principal, operation, team_id`
	if f.Limit > 0 {
		args = append(args, f.Limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	rows, err := r.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list setup grants: %w", err)
	}
	defer rows.Close()
	var out []*domain.SetupGrant
	for rows.Next() {
		g, err := scanSetupGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// RevokeSetupGrants implements domain.SetupGrantStore.
func (r setupGrants) RevokeSetupGrants(ctx context.Context, f domain.SetupGrantFilter, by domain.SetupGrantActor, at time.Time) (int64, error) {
	f.IncludeRevoked = false
	cond, args := setupGrantsWhere(f, []any{setupMillis(at), by.Subject, by.Username, by.Kind})
	res, err := r.DB.ExecContext(ctx, `UPDATE setup_grants SET state = 'revoked', revoked_at = $1, revoked_by = $2, revoked_by_name = $3, revoked_by_kind = $4`+cond, args...)
	if err != nil {
		return 0, fmt.Errorf("revoke setup grants: %w", err)
	}
	return res.RowsAffected()
}

// GetSetupGrantCall implements domain.SetupGrantStore.
func (r setupGrants) GetSetupGrantCall(ctx context.Context, adminID, key string) (*domain.SetupGrantCall, error) {
	c := domain.SetupGrantCall{AdminID: adminID, Key: key}
	var (
		response string
		at       int64
	)
	err := r.DB.QueryRowContext(ctx, `SELECT request_hash, response, created_at FROM setup_grant_calls WHERE admin_id = $1 AND idempotency_key = $2`,
		adminID, key).Scan(&c.RequestHash, &response, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: setup grant call", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read setup grant call: %w", err)
	}
	c.Response, c.CreatedAt = []byte(response), setupTime(at)
	return &c, nil
}

// CreateSetupGrantCall implements domain.SetupGrantStore.
func (r setupGrants) CreateSetupGrantCall(ctx context.Context, c *domain.SetupGrantCall) error {
	return r.exec(ctx, "save setup grant call", `INSERT INTO setup_grant_calls (admin_id, idempotency_key, request_hash, response, created_at) VALUES ($1, $2, $3, $4, $5)`,
		c.AdminID, c.Key, c.RequestHash, string(c.Response), setupMillis(c.CreatedAt))
}

// CreateSetupGrantEvent implements domain.SetupGrantStore.
func (r setupGrants) CreateSetupGrantEvent(ctx context.Context, e *domain.SetupGrantEvent) error {
	operations, err := json.Marshal(e.Operations)
	if err != nil {
		return err
	}
	teams, err := json.Marshal(e.TeamIDs)
	if err != nil {
		return err
	}
	return r.exec(ctx, "save setup grant event", `INSERT INTO setup_grant_events (at, actor, actor_name, actor_kind, action, service_principal, operations, team_ids, note, detail, revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		setupMillis(e.At), e.Actor.Subject, e.Actor.Username, e.Actor.Kind, e.Action, e.ServicePrincipal, string(operations), string(teams), e.Note, e.Detail, e.Revision)
}

// ListSetupGrantEvents implements domain.SetupGrantStore.
func (r setupGrants) ListSetupGrantEvents(ctx context.Context, limit int) ([]*domain.SetupGrantEvent, error) {
	rows, err := r.DB.QueryContext(ctx, `SELECT at, actor, actor_name, actor_kind, action, service_principal, operations, team_ids, note, detail, revision
		FROM setup_grant_events ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list setup grant events: %w", err)
	}
	defer rows.Close()
	var out []*domain.SetupGrantEvent
	for rows.Next() {
		var (
			e                 domain.SetupGrantEvent
			at                int64
			operations, teams string
		)
		if err := rows.Scan(&at, &e.Actor.Subject, &e.Actor.Username, &e.Actor.Kind, &e.Action, &e.ServicePrincipal, &operations, &teams, &e.Note, &e.Detail, &e.Revision); err != nil {
			return nil, fmt.Errorf("scan setup grant event: %w", err)
		}
		if err := errors.Join(json.Unmarshal([]byte(operations), &e.Operations), json.Unmarshal([]byte(teams), &e.TeamIDs)); err != nil {
			return nil, fmt.Errorf("scan setup grant event: %w", err)
		}
		e.At = setupTime(at)
		out = append(out, &e)
	}
	return out, rows.Err()
}
