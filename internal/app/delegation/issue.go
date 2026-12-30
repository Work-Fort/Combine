package delegation

import (
	"context"
	"errors"
	"slices"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// setupPath is how a service may get a setup grant for its call. It is only there for
// the operations that can be opted in to.
type setupPath struct {
	service, operation string
	// rule is the opt-in from before anything was read from Hive for this call, or nil.
	rule *domain.SetupGrantRule
}

func (p *setupPath) enabled() bool {
	return p != nil && p.rule != nil && p.rule.State == domain.SetupRuleEnabled
}

// setupPath returns nil if the call isn't about an operation of setup grants, or if the
// caller has nothing for that operation in any team: no permission by hand, no active
// grant and no rule that is on.
func (g *Gate) setupPath(ctx context.Context, rules domain.Rules, caller domain.Caller, capability string) (*setupPath, *Error) {
	operation, ok := domain.SetupOperation(capability)
	if !ok || !rules.CanDelegate(caller, capability) {
		return nil, nil
	}
	p := &setupPath{service: caller.Subject, operation: operation}
	var err error
	if p.rule, err = findRule(ctx, g.cfg.Store, p.service, p.operation); err != nil {
		return nil, setupStoreError(ctx, err)
	}
	if p.enabled() || p.rule != nil && p.rule.ActiveGrants > 0 || rules.MayDelegateSomewhere(caller, capability) {
		return p, nil
	}
	// Grants outlive their rules.
	grants, err := g.cfg.Store.ListSetupGrants(ctx, domain.SetupGrantFilter{ServicePrincipal: p.service, Operations: []string{p.operation}, Limit: 1})
	if err != nil {
		return nil, setupStoreError(ctx, err)
	}
	if len(grants) == 0 {
		return nil, nil
	}
	return p, nil
}

func setupStoreError(ctx context.Context, err error) *Error {
	log.FromContext(ctx).Error("cannot read or save setup grants", "err", err)
	return unavailable("Combine can't check this permission now. Try again.", "store error")
}

func missingTeam() *Error {
	return unavailable("Combine doesn't know this team or project yet. Try again.", "team or project missing in the directory")
}

// reread asks Hive for its teams once. If a grant may have to be issued, it returns the
// answer too, which must be from this call.
func (g *Gate) reread(ctx context.Context, setup *setupPath) (domain.Rules, *domain.TeamSnapshot, error) {
	if g.cfg.History == nil || !setup.enabled() {
		rules, err := g.refresh(ctx)
		return rules, nil, err
	}
	snap, err := g.cfg.History.FreshTeams(ctx)
	return g.cfg.Policies.Latest(ctx), snap, err
}

// setupGrant decides by the setup grants about a call whose actor may make it. It issues
// one if the opt-in covers the team. snap is what Hive answered to this call, or nil.
func (g *Gate) setupGrant(ctx context.Context, caller domain.Caller, grant *Grant, setup *setupPath, snap *domain.TeamSnapshot) (*Grant, *Error) {
	req := grant.Request
	teamID := req.Claim.TeamID
	existing, err := findGrant(ctx, g.cfg.Store, setup.service, setup.operation, teamID)
	switch {
	case err != nil:
		return nil, setupStoreError(ctx, err)
	case existing != nil && !existing.Revoked:
		return grant, nil
	case existing != nil:
		return nil, denied("the setup grant for this team was revoked")
	case !setup.enabled():
		return nil, denied("the service has no " + req.Operation.Permission + " for this team")
	case g.cfg.History == nil:
		return nil, unavailable("Combine can't ask Hive about this team now. Try again.", "no Hive to prove when the team was created")
	}

	// Every tip that this call has read, of directories and checkpoints, oldest first.
	var seen []domain.TeamHistoryTip
	var result proof
	for attempt := range 2 {
		if attempt > 0 || snap == nil {
			var rules domain.Rules
			if rules, snap, err = g.reread(ctx, setup); err != nil {
				log.FromContext(ctx).Warn("cannot read the teams from Hive", "err", err)
				snap = nil
			}
			// An earlier answer never stands in for this one, and a team that is missing
			// says nothing about the history.
			if snap == nil || !knows(snap, teamID, req.ProjectID) || !known(rules, req) {
				return nil, g.keep(ctx, setup, seen, missingTeam())
			}
			var refused *Error
			if grant, refused = g.checkActor(ctx, rules, req); refused != nil {
				return nil, g.keep(ctx, setup, seen, refused)
			}
			// By hand, while Hive was asked.
			if mayDelegate(rules, caller, req) {
				return grant, nil
			}
		} else if !knows(snap, teamID, req.ProjectID) {
			return nil, missingTeam()
		}
		if snap.Tip != nil {
			if why := rewrittenSince(seen, *snap.Tip); why != "" {
				result = proof{suspend: why}
				break
			}
		}
		result = g.prove(ctx, setup.rule, snap, teamID)
		if snap.Tip != nil && !contradictory(snap) {
			seen = append(seen, *snap.Tip)
		}
		if result.advanced == nil {
			break
		}
		seen = append(seen, *result.advanced)
	}
	if result.advanced != nil {
		return nil, g.keep(ctx, setup, seen, unavailable("Hive is creating teams at the moment. Try again.", "the team history advanced twice"))
	}
	if result.refused != nil {
		return nil, g.keep(ctx, setup, seen, result.refused)
	}
	if refused := g.settle(ctx, setup, teamID, seen, result.suspend); refused != nil {
		return nil, refused
	}
	return grant, nil
}

// proof is what one directory says about a team. All fields are empty if the opt-in
// covers it.
type proof struct {
	refused *Error
	suspend domain.SetupSuspension
	// advanced is the tip of the checkpoint, if teams were created after the directory
	// was read. Both have to be read again then.
	advanced *domain.TeamHistoryTip
}

// prove checks whether Hive created a team after the opt-in, and whether its history up
// to then is still the same.
func (g *Gate) prove(ctx context.Context, rule *domain.SetupGrantRule, snap *domain.TeamSnapshot, teamID string) proof {
	if snap.Tip == nil || contradictory(snap) {
		return proof{refused: denied("Hive sent no usable team history")}
	}
	tip, cutoff := *snap.Tip, rule.Cutoff
	if why := rewritten(cutoff, tip); why != "" {
		return proof{suspend: why}
	}
	// The contract compares only what one call has read, so this doesn't suspend.
	if why := rewritten(rule.Observed, tip); why != "" {
		log.FromContext(ctx).Warn("Hive's team history is behind what an earlier call saw", "service", rule.ServicePrincipal, "operation", rule.Operation,
			"reason", why, "observed_seq", rule.Observed.Seq, "seq", tip.Seq)
	}

	var digest string
	boundary := slices.IndexFunc(snap.Teams, func(t domain.Team) bool { return cutoff.Seq > 0 && t.CreatedSeq == cutoff.Seq })
	switch {
	case tip.Seq == cutoff.Seq:
		digest = tip.Digest
	case boundary >= 0:
		digest = snap.Teams[boundary].CreationHistoryDigest
	default:
		point, err := g.cfg.History.TeamCheckpoint(ctx, cutoff.Seq)
		if err != nil {
			log.FromContext(ctx).Warn("cannot read a checkpoint of the team history from Hive", "err", err)
			return proof{refused: unavailable("Combine can't check with Hive when this team was created. Try again.", "no checkpoint of the team history")}
		}
		if point.Tip.Epoch == "" || point.Tip.Digest == "" || point.Digest == "" || point.Seq != cutoff.Seq {
			return proof{refused: denied("Hive sent an unusable checkpoint of the team history")}
		}
		if why := rewritten(tip, point.Tip); why != "" {
			return proof{suspend: why}
		}
		if point.Digest == cutoff.Digest && point.Tip.Seq > tip.Seq {
			return proof{advanced: &point.Tip}
		}
		digest = point.Digest
	}
	if digest == "" {
		return proof{refused: denied("Hive sent no digest for the opt-in")}
	}
	if digest != cutoff.Digest {
		return proof{suspend: domain.SetupHistoryMismatch}
	}

	i := slices.IndexFunc(snap.Teams, func(t domain.Team) bool { return t.ID == teamID })
	switch {
	case i < 0:
		return proof{refused: missingTeam()}
	case snap.Teams[i].CreatedSeq == 0 || snap.Teams[i].CreationHistoryDigest == "":
		return proof{refused: denied("Hive doesn't say when it created the team")}
	case snap.Teams[i].CreatedSeq <= cutoff.Seq:
		return proof{refused: denied("the team is from before the opt-in")}
	}
	return proof{}
}

// contradictory reports whether the numbers and digests of a directory can't all be true.
func contradictory(snap *domain.TeamSnapshot) bool {
	seen := map[uint64]bool{}
	for _, t := range snap.Teams {
		n := t.CreatedSeq
		if n == 0 {
			continue
		}
		if seen[n] || n > snap.Tip.Seq || n == snap.Tip.Seq && t.CreationHistoryDigest != "" && t.CreationHistoryDigest != snap.Tip.Digest {
			return true
		}
		seen[n] = true
	}
	return false
}

// rewritten says how a later answer shows that Hive's history was changed since an
// earlier one, or "". New teams are no change.
func rewritten(before, after domain.TeamHistoryTip) domain.SetupSuspension {
	switch {
	case after.Epoch != before.Epoch:
		return domain.SetupEpochChanged
	case after.Seq < before.Seq:
		return domain.SetupHistoryRegressed
	case after.Seq == before.Seq && after.Digest != before.Digest:
		return domain.SetupHistoryMismatch
	}
	return ""
}

func rewrittenSince(seen []domain.TeamHistoryTip, after domain.TeamHistoryTip) domain.SetupSuspension {
	for _, before := range seen {
		if why := rewritten(before, after); why != "" {
			return why
		}
	}
	return ""
}

// knows reports whether Hive's answer has the team, and the project if there is one.
func knows(snap *domain.TeamSnapshot, teamID, projectID string) bool {
	team, project := false, projectID == ""
	for _, t := range snap.Teams {
		team = team || t.ID == teamID
		project = project || slices.ContainsFunc(t.Projects, func(p domain.TeamProject) bool { return p.ID == projectID })
	}
	return team && project
}

// errSetupRefused ends a transaction that must save nothing.
var errSetupRefused = errors.New("no setup grant")

// settle saves the grant, or the suspension if there is a reason for one. Whatever an
// administrator committed first wins.
func (g *Gate) settle(ctx context.Context, setup *setupPath, teamID string, seen []domain.TeamHistoryTip, suspend domain.SetupSuspension) *Error {
	reason := ""
	err := g.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		revision, err := tx.LockSetupGrants(ctx)
		if err != nil {
			return err
		}
		rule, err := findRule(ctx, tx, setup.service, setup.operation)
		if err != nil {
			return err
		}
		if !setup.current(rule) {
			reason = "the opt-in was changed in the meantime"
			return errSetupRefused
		}
		now := time.Now()
		if suspend != "" {
			reason = "the opt-in was suspended: " + string(suspend)
			rule.State, rule.Suspension, rule.Revision = domain.SetupRuleSuspended, suspend, revision+1
			rule.UpdatedBy, rule.UpdatedAt = domain.SetupGrantActor{}, now
			return errors.Join(tx.SetSetupGrantRevision(ctx, revision+1), tx.SaveSetupGrantRule(ctx, rule), tx.CreateSetupGrantEvent(ctx, &domain.SetupGrantEvent{
				At: now, Action: "suspend", ServicePrincipal: rule.ServicePrincipal, Operations: []string{rule.Operation}, Detail: string(suspend), Revision: revision + 1,
			}))
		}
		existing, err := findGrant(ctx, tx, setup.service, setup.operation, teamID)
		if err != nil {
			return err
		}
		if existing != nil && existing.Revoked {
			reason = "the setup grant for this team was revoked"
			return errSetupRefused
		}
		if err := observe(ctx, tx, rule, seen); err != nil || existing != nil {
			return err
		}
		return tx.CreateSetupGrant(ctx, &domain.SetupGrant{
			ServicePrincipal: setup.service, Operation: setup.operation, TeamID: teamID, RuleRevision: rule.Revision, IssuedAt: now,
		})
	})
	logger := log.FromContext(ctx).With("service", setup.service, "operation", setup.operation, "team", teamID)
	switch {
	case err != nil && !errors.Is(err, errSetupRefused):
		return setupStoreError(ctx, err)
	case reason != "":
		if suspend != "" && err == nil {
			logger.Error("Hive's team history isn't the one of the opt-in any more, so no setup grants are issued until an administrator enables them again", "reason", suspend)
		}
		return denied(reason)
	}
	logger.Info("issued a setup grant for a new team")
	return nil
}

// current reports whether rule is still the opt-in that this call checked.
func (p *setupPath) current(rule *domain.SetupGrantRule) bool {
	return rule != nil && rule.State == domain.SetupRuleEnabled && rule.Cutoff == p.rule.Cutoff
}

// keep saves the newest tip that a call has read although it got no grant. It returns the
// refusal of the call.
func (g *Gate) keep(ctx context.Context, setup *setupPath, seen []domain.TeamHistoryTip, refused *Error) *Error {
	if !slices.ContainsFunc(seen, func(t domain.TeamHistoryTip) bool {
		return t.Epoch == setup.rule.Cutoff.Epoch && t.Seq > setup.rule.Observed.Seq
	}) {
		return refused
	}
	err := g.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		if _, err := tx.LockSetupGrants(ctx); err != nil {
			return err
		}
		rule, err := findRule(ctx, tx, setup.service, setup.operation)
		if err != nil || !setup.current(rule) {
			return err
		}
		return observe(ctx, tx, rule, seen)
	})
	if err != nil {
		return setupStoreError(ctx, err)
	}
	return refused
}

// observe moves the observed tip of a rule forward, never back.
func observe(ctx context.Context, tx domain.Store, rule *domain.SetupGrantRule, seen []domain.TeamHistoryTip) error {
	newest := rule.Observed
	for _, t := range seen {
		if t.Epoch == rule.Cutoff.Epoch && t.Seq > newest.Seq {
			newest = t
		}
	}
	if newest == rule.Observed {
		return nil
	}
	rule.Observed = newest
	return tx.SaveSetupGrantRule(ctx, rule)
}
