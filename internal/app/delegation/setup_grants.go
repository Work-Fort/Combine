package delegation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Refusals of changes to the setup grants that aren't an *Error.
var (
	// ErrNotPolicyAdmin is for everybody without policy:admin, delegated administrators
	// included.
	ErrNotPolicyAdmin = errors.New("setup grants need policy:admin")
	// ErrSetupGrantRequest is for a request that lacks something or names something that
	// can't be opted in to.
	ErrSetupGrantRequest = errors.New("invalid request")
)

const (
	capPolicyAdmin = "policy:admin"
	maxKey         = 128
	maxNote        = 1024
	// maxNames bounds the lists of a request, which become arguments of a query.
	maxNames         = 1000
	defaultGrantPage = 100
	maxGrantPage     = 500
)

// SetupGrantsConfig is what SetupGrants works with.
type SetupGrantsConfig struct {
	Policies domain.Policies
	Store    domain.Store
	// History is nil without a Hive. Then nothing can be enabled.
	History domain.TeamHistory
}

// SetupGrants lets the policy administrator opt in to setup grants for newly created
// teams, by the rules of workfort/common/v1/delegation_opt_in.proto. The Gate issues
// them. Every method takes a verified caller.
type SetupGrants struct{ cfg SetupGrantsConfig }

// NewSetupGrants returns a SetupGrants.
func NewSetupGrants(cfg SetupGrantsConfig) *SetupGrants { return &SetupGrants{cfg: cfg} }

type setupGrantsKey struct{}

// WithSetupGrants returns a copy of ctx with s attached.
func WithSetupGrants(ctx context.Context, s *SetupGrants) context.Context {
	return context.WithValue(ctx, setupGrantsKey{}, s)
}

// SetupGrantsFromContext returns the SetupGrants in ctx, or nil, which refuses everybody.
func SetupGrantsFromContext(ctx context.Context) *SetupGrants {
	s, _ := ctx.Value(setupGrantsKey{}).(*SetupGrants)
	return s
}

func (s *SetupGrants) authorize(ctx context.Context, admin domain.Caller) error {
	if s == nil || s.cfg.Policies == nil || admin.Subject == "" || !s.cfg.Policies.Latest(ctx).Allows(admin, capPolicyAdmin, "", "") {
		return ErrNotPolicyAdmin
	}
	return nil
}

func badRequest(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSetupGrantRequest, fmt.Sprintf(format, args...))
}

// checkName requires an exact ID, never a pattern or a group.
func checkName(field, name string) error {
	switch {
	case name == "":
		return badRequest("%s is required", field)
	case len(name) > maxField:
		return badRequest("%s is too long", field)
	case strings.ContainsAny(name, "*?") || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return badRequest("%s must be one exact name", field)
	}
	return nil
}

func checkNames(service string, operations []string) error {
	if err := checkName("service_principal", service); err != nil {
		return err
	}
	if len(operations) == 0 || len(operations) > maxNames {
		return badRequest("operations must name at least one operation, and at most %d", maxNames)
	}
	for _, op := range operations {
		if !slices.Contains(domain.SetupOperations(), op) {
			return badRequest("%q can't be opted in to", op)
		}
	}
	return nil
}

func checkNote(note string) error {
	if len(note) > maxNote || strings.ContainsRune(note, 0) {
		return badRequest("note is too long or not plain text")
	}
	return nil
}

func checkKey(key string) error {
	if key == "" || len(key) > maxKey || strings.ContainsRune(key, 0) {
		return badRequest("idempotency_key is required, with at most %d characters", maxKey)
	}
	return nil
}

func stale() *Error {
	return &Error{
		Code:    commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE,
		Message: "Somebody changed the setup grants in the meantime. Load them again.",
	}
}

// ListRules returns every rule that was ever enabled.
func (s *SetupGrants) ListRules(ctx context.Context, admin domain.Caller) (*commonv1.ListSetupGrantRulesResponse, error) {
	if err := s.authorize(ctx, admin); err != nil {
		return nil, err
	}
	out := &commonv1.ListSetupGrantRulesResponse{Operations: domain.SetupOperations()}
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		revision, err := tx.LockSetupGrants(ctx)
		if err != nil {
			return err
		}
		rules, err := tx.ListSetupGrantRules(ctx)
		if err != nil {
			return err
		}
		out.Revision, out.Rules = &revision, nil
		for _, r := range rules {
			out.Rules = append(out.Rules, ruleMessage(r))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Enable turns operations on. Each one that is off gets a new cutoff, which Hive tells
// now. Those that are on keep theirs.
func (s *SetupGrants) Enable(ctx context.Context, admin domain.Caller, req *commonv1.EnableSetupGrantsRequest) (*commonv1.EnableSetupGrantsResponse, error) {
	if err := s.authorize(ctx, admin); err != nil {
		return nil, err
	}
	if err := errors.Join(checkKey(req.GetIdempotencyKey()), checkNames(req.GetServicePrincipal(), req.GetOperations()), checkNote(req.GetNote())); err != nil {
		return nil, err
	}
	if req.BaseRevision == nil {
		return nil, badRequest("base_revision is required")
	}
	c, err := newChange(admin, "enable", req.GetIdempotencyKey(), req)
	if err != nil {
		return nil, err
	}
	out := &commonv1.EnableSetupGrantsResponse{}

	// Whether Hive is needed. All of it is checked again below.
	var off bool
	done := false
	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		revision, err := tx.LockSetupGrants(ctx)
		if err != nil {
			return err
		}
		if done, err = c.replay(ctx, tx, out); done || err != nil {
			return err
		}
		if revision != req.GetBaseRevision() {
			return stale()
		}
		for _, op := range req.GetOperations() {
			rule, err := findRule(ctx, tx, req.GetServicePrincipal(), op)
			if err != nil {
				return err
			}
			off = off || rule == nil || rule.State != domain.SetupRuleEnabled
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if done {
		return out, nil
	}
	var cutoff domain.TeamHistoryTip
	if off {
		tip, refused := s.cutoff(ctx)
		if refused != nil {
			return nil, refused
		}
		cutoff = *tip
	}

	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		revision, err := tx.LockSetupGrants(ctx)
		if err != nil {
			return err
		}
		if done, err := c.replay(ctx, tx, out); done || err != nil {
			return err
		}
		// Nothing was turned off since the check above if this is the same.
		if revision != req.GetBaseRevision() {
			return stale()
		}
		if off {
			revision++
			if err := tx.SetSetupGrantRevision(ctx, revision); err != nil {
				return err
			}
		}
		for _, op := range req.GetOperations() {
			rule, err := findRule(ctx, tx, req.GetServicePrincipal(), op)
			if err != nil {
				return err
			}
			if rule == nil {
				rule = &domain.SetupGrantRule{ServicePrincipal: req.GetServicePrincipal(), Operation: op}
			}
			if rule.State != domain.SetupRuleEnabled {
				rule.State, rule.Suspension, rule.Cutoff, rule.Observed = domain.SetupRuleEnabled, "", cutoff, cutoff
				if err := c.save(ctx, tx, rule, revision); err != nil {
					return err
				}
			}
			out.Rules = append(out.Rules, ruleMessage(rule))
		}
		out.Revision = revision
		return c.finish(ctx, tx, out, req.GetServicePrincipal(), req.GetOperations(), req.GetNote(), revision)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// cutoff asks Hive where its history is now. A stored directory never counts.
func (s *SetupGrants) cutoff(ctx context.Context) (*domain.TeamHistoryTip, *Error) {
	const message = "Combine can't read the teams from Hive now, so nothing was changed. Try again."
	if s.cfg.History == nil {
		return nil, unavailable(message, "no Hive is configured")
	}
	snap, err := s.cfg.History.FreshTeams(ctx)
	switch {
	case err != nil:
		return nil, unavailable(message, "Hive can't be read: "+err.Error())
	case snap.Tip == nil || contradictory(snap):
		return nil, unavailable("Hive doesn't say in which order it created its teams, so nothing was changed.", "no usable team history")
	}
	return snap.Tip, nil
}

// Disable stops new grants. Those that were issued keep working. It never asks Hive.
func (s *SetupGrants) Disable(ctx context.Context, admin domain.Caller, req *commonv1.DisableSetupGrantsRequest) (*commonv1.DisableSetupGrantsResponse, error) {
	if err := s.authorize(ctx, admin); err != nil {
		return nil, err
	}
	if err := errors.Join(checkKey(req.GetIdempotencyKey()), checkNames(req.GetServicePrincipal(), req.GetOperations()), checkNote(req.GetNote())); err != nil {
		return nil, err
	}
	c, err := newChange(admin, "disable", req.GetIdempotencyKey(), req)
	if err != nil {
		return nil, err
	}
	out := &commonv1.DisableSetupGrantsResponse{}
	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		revision, err := tx.LockSetupGrants(ctx)
		if err != nil {
			return err
		}
		if done, err := c.replay(ctx, tx, out); done || err != nil {
			return err
		}
		if req.BaseRevision != nil && req.GetBaseRevision() != revision {
			return stale()
		}
		next := revision
		for _, op := range req.GetOperations() {
			rule, err := findRule(ctx, tx, req.GetServicePrincipal(), op)
			if err != nil {
				return err
			}
			if rule == nil {
				continue
			}
			if rule.State != domain.SetupRuleDisabled {
				next = revision + 1
				rule.State, rule.Suspension = domain.SetupRuleDisabled, ""
				if err := c.save(ctx, tx, rule, next); err != nil {
					return err
				}
			}
			out.Rules = append(out.Rules, ruleMessage(rule))
		}
		if next != revision {
			if err := tx.SetSetupGrantRevision(ctx, next); err != nil {
				return err
			}
		}
		out.Revision = next
		return c.finish(ctx, tx, out, req.GetServicePrincipal(), req.GetOperations(), req.GetNote(), next)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListGrants returns a page of the grants, whatever the state of their rules.
func (s *SetupGrants) ListGrants(ctx context.Context, admin domain.Caller, req *commonv1.ListSetupGrantsRequest) (*commonv1.ListSetupGrantsResponse, error) {
	if err := s.authorize(ctx, admin); err != nil {
		return nil, err
	}
	f := domain.SetupGrantFilter{ServicePrincipal: req.GetServicePrincipal(), IncludeRevoked: req.GetIncludeRevoked()}
	if op := req.GetOperation(); op != "" {
		f.Operations = []string{op}
	}
	if team := req.GetTeamId(); team != "" {
		f.TeamIDs = []string{team}
	}
	if token := req.GetPageToken(); token != "" {
		var after [3]string
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || json.Unmarshal(raw, &after) != nil {
			return nil, badRequest("page_token is not from an earlier page")
		}
		f.After = &domain.SetupGrant{ServicePrincipal: after[0], Operation: after[1], TeamID: after[2]}
	}
	limit := defaultGrantPage
	if n := req.GetLimit(); n > 0 {
		limit = int(min(n, maxGrantPage))
	}
	f.Limit = limit + 1
	grants, err := s.cfg.Store.ListSetupGrants(ctx, f)
	if err != nil {
		return nil, err
	}
	out := &commonv1.ListSetupGrantsResponse{}
	if len(grants) > limit {
		grants = grants[:limit]
		last := grants[limit-1]
		raw, err := json.Marshal([3]string{last.ServicePrincipal, last.Operation, last.TeamID})
		if err != nil {
			return nil, err
		}
		out.NextPageToken = base64.RawURLEncoding.EncodeToString(raw)
	}
	for _, g := range grants {
		out.Grants = append(out.Grants, grantMessage(g))
	}
	return out, nil
}

// Revoke ends one grant for good. It returns domain.ErrNotFound if there is none.
func (s *SetupGrants) Revoke(ctx context.Context, admin domain.Caller, req *commonv1.RevokeSetupGrantRequest) (*commonv1.RevokeSetupGrantResponse, error) {
	if err := s.authorize(ctx, admin); err != nil {
		return nil, err
	}
	if err := errors.Join(checkName("service_principal", req.GetServicePrincipal()), checkName("operation", req.GetOperation()),
		checkName("team_id", req.GetTeamId()), checkNote(req.GetNote())); err != nil {
		return nil, err
	}
	var out *commonv1.RevokeSetupGrantResponse
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		revision, err := tx.LockSetupGrants(ctx)
		if err != nil {
			return err
		}
		find := func() (*domain.SetupGrant, error) {
			return tx.GetSetupGrant(ctx, req.GetServicePrincipal(), req.GetOperation(), req.GetTeamId())
		}
		grant, err := find()
		if err != nil {
			return err
		}
		if !grant.Revoked {
			f := domain.SetupGrantFilter{ServicePrincipal: grant.ServicePrincipal, Operations: []string{grant.Operation}, TeamIDs: []string{grant.TeamID}}
			if _, err := revoke(ctx, tx, "revoke", f, actorOf(admin), req.GetNote(), revision); err != nil {
				return err
			}
			if grant, err = find(); err != nil {
				return err
			}
		}
		out = &commonv1.RevokeSetupGrantResponse{Grant: grantMessage(grant)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// BulkRevoke ends the grants that match for good. It changes no rule.
func (s *SetupGrants) BulkRevoke(ctx context.Context, admin domain.Caller, req *commonv1.BulkRevokeSetupGrantsRequest) (*commonv1.BulkRevokeSetupGrantsResponse, error) {
	if err := s.authorize(ctx, admin); err != nil {
		return nil, err
	}
	if err := errors.Join(checkNames(req.GetServicePrincipal(), req.GetOperations()), checkNote(req.GetNote())); err != nil {
		return nil, err
	}
	teams := req.GetTeamIds()
	if req.GetAllTeams() == (len(teams) > 0) || len(teams) > maxNames {
		return nil, badRequest("set either team_ids, with at most %d teams, or all_teams", maxNames)
	}
	for _, id := range teams {
		if err := checkName("team_ids", id); err != nil {
			return nil, err
		}
	}
	out := &commonv1.BulkRevokeSetupGrantsResponse{}
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		revision, err := tx.LockSetupGrants(ctx)
		if err != nil {
			return err
		}
		f := domain.SetupGrantFilter{ServicePrincipal: req.GetServicePrincipal(), Operations: req.GetOperations(), TeamIDs: teams}
		n, err := revoke(ctx, tx, "bulk-revoke", f, actorOf(admin), req.GetNote(), revision)
		out.RevokedCount = uint32(n) //nolint:gosec // a number of teams
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func revoke(ctx context.Context, tx domain.Store, action string, f domain.SetupGrantFilter, by domain.SetupGrantActor, note string, revision int64) (int64, error) {
	now := time.Now()
	n, err := tx.RevokeSetupGrants(ctx, f, by, now)
	if err != nil {
		return 0, err
	}
	return n, tx.CreateSetupGrantEvent(ctx, &domain.SetupGrantEvent{
		At: now, Actor: by, Action: action, ServicePrincipal: f.ServicePrincipal, Operations: f.Operations, TeamIDs: f.TeamIDs,
		Note: note, Detail: fmt.Sprintf("%d revoked", n), Revision: revision,
	})
}

// change is a change of rules by an administrator, which may be repeated.
type change struct {
	action, key, hash string
	by                domain.SetupGrantActor
	at                time.Time
}

func newChange(admin domain.Caller, action, key string, req proto.Message) (*change, error) {
	hash, err := RequestHash(req)
	if err != nil {
		return nil, err
	}
	return &change{action: action, key: key, hash: action + ":" + hash, by: actorOf(admin), at: time.Now()}, nil
}

// replay fills out with the first answer if the key was used before.
func (c *change) replay(ctx context.Context, tx domain.Store, out proto.Message) (bool, error) {
	call, err := tx.GetSetupGrantCall(ctx, c.by.Subject, c.key)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	case call.RequestHash != c.hash:
		return false, &Error{
			Code:    commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT,
			Message: "This idempotency key was used for another request.",
		}
	}
	return true, wire.Unmarshal(call.Response, out)
}

func (c *change) save(ctx context.Context, tx domain.Store, rule *domain.SetupGrantRule, revision int64) error {
	rule.Revision, rule.UpdatedBy, rule.UpdatedAt = revision, c.by, c.at
	return tx.SaveSetupGrantRule(ctx, rule)
}

// finish keeps the answer and records the change.
func (c *change) finish(ctx context.Context, tx domain.Store, out proto.Message, service string, operations []string, note string, revision int64) error {
	response, err := wire.Marshal(out)
	if err != nil {
		return err
	}
	if err := tx.CreateSetupGrantCall(ctx, &domain.SetupGrantCall{AdminID: c.by.Subject, Key: c.key, RequestHash: c.hash, Response: response, CreatedAt: c.at}); err != nil {
		return err
	}
	return tx.CreateSetupGrantEvent(ctx, &domain.SetupGrantEvent{
		At: c.at, Actor: c.by, Action: c.action, ServicePrincipal: service, Operations: operations, Note: note, Revision: revision,
	})
}

// findRule returns nil if there is none.
func findRule(ctx context.Context, st domain.SetupGrantStore, service, operation string) (*domain.SetupGrantRule, error) {
	rule, err := st.GetSetupGrantRule(ctx, service, operation)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return rule, err
}

// findGrant returns nil if there is none.
func findGrant(ctx context.Context, st domain.SetupGrantStore, service, operation, teamID string) (*domain.SetupGrant, error) {
	grant, err := st.GetSetupGrant(ctx, service, operation, teamID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return grant, err
}

func actorOf(c domain.Caller) domain.SetupGrantActor {
	kind := c.Principal.Kind
	if kind == "" && c.IsHuman() {
		kind = domain.PrincipalUser
	}
	return domain.SetupGrantActor{Subject: c.Subject, Username: c.Username, Kind: kind}
}

func actorMessage(a domain.SetupGrantActor) *commonv1.ActorRef {
	if a == (domain.SetupGrantActor{}) {
		return nil
	}
	return &commonv1.ActorRef{Subject: a.Subject, Username: a.Username, Kind: a.Kind}
}

func timeMessage(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t.Truncate(time.Millisecond))
}

func ruleMessage(r *domain.SetupGrantRule) *commonv1.SetupGrantRule {
	out := &commonv1.SetupGrantRule{
		ServicePrincipal: r.ServicePrincipal, Operation: r.Operation,
		Cutoff:   &commonv1.SetupGrantCutoff{DirectoryEpoch: r.Cutoff.Epoch, OptInAfterSeq: proto.Uint64(r.Cutoff.Seq), CutoffDigest: r.Cutoff.Digest},
		Revision: r.Revision, UpdatedBy: actorMessage(r.UpdatedBy), UpdatedAt: timeMessage(r.UpdatedAt), ActiveGrantCount: r.ActiveGrants,
	}
	switch r.State {
	case domain.SetupRuleEnabled:
		out.State = commonv1.SetupGrantRuleState_SETUP_GRANT_RULE_STATE_ENABLED
	case domain.SetupRuleDisabled:
		out.State = commonv1.SetupGrantRuleState_SETUP_GRANT_RULE_STATE_DISABLED
	case domain.SetupRuleSuspended:
		out.State = commonv1.SetupGrantRuleState_SETUP_GRANT_RULE_STATE_SUSPENDED
	}
	switch r.Suspension {
	case domain.SetupEpochChanged:
		out.SuspensionReason = commonv1.SetupGrantSuspensionReason_SETUP_GRANT_SUSPENSION_REASON_EPOCH_CHANGED
	case domain.SetupHistoryRegressed:
		out.SuspensionReason = commonv1.SetupGrantSuspensionReason_SETUP_GRANT_SUSPENSION_REASON_HISTORY_REGRESSED
	case domain.SetupHistoryMismatch:
		out.SuspensionReason = commonv1.SetupGrantSuspensionReason_SETUP_GRANT_SUSPENSION_REASON_HISTORY_MISMATCH
	}
	return out
}

func grantMessage(g *domain.SetupGrant) *commonv1.SetupGrant {
	out := &commonv1.SetupGrant{
		ServicePrincipal: g.ServicePrincipal, Operation: g.Operation, TeamId: g.TeamID, State: commonv1.SetupGrantState_SETUP_GRANT_STATE_ACTIVE,
		RuleRevision: g.RuleRevision, IssuedAt: timeMessage(g.IssuedAt),
	}
	if g.Revoked {
		out.State = commonv1.SetupGrantState_SETUP_GRANT_STATE_REVOKED
		out.RevokedAt, out.RevokedBy = timeMessage(g.RevokedAt), actorMessage(g.RevokedBy)
	}
	return out
}
