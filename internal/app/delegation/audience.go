package delegation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/principal"
)

// maxPlannedAgents bounds how many agents a preview may count.
const maxPlannedAgents = 1000

const audienceField = "requested_audience"

// Audience returns who would see the new repository of g, for the scope that was
// asked for, by the rules in force. planned are the IDs of agents that count as
// if they were in the team already; they get no rights from it. If the scope can't
// be kept, the audience is nil and the reasons say why: it never becomes another
// scope.
func (g *Gate) Audience(ctx context.Context, grant *Grant, scope commonv1.AudienceScope, planned []string) (*commonv1.EffectiveAudience, []*commonv1.BlockedReason, *Error) {
	blocked := func(code, message string) (*commonv1.EffectiveAudience, []*commonv1.BlockedReason, *Error) {
		return nil, []*commonv1.BlockedReason{{Code: code, Message: message, Field: audienceField}}, nil
	}
	switch scope {
	case commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM, commonv1.AudienceScope_AUDIENCE_SCOPE_FORT:
	case commonv1.AudienceScope_AUDIENCE_SCOPE_MEMBERS:
		return blocked("isolation_unsupported", "A repository can't be limited to named members. Choose the team.")
	case commonv1.AudienceScope_AUDIENCE_SCOPE_PUBLIC:
		return blocked("audience_unsupported", "People who aren't signed in can't see repositories on this server.")
	default:
		return blocked("audience_required", "Choose who may see the repository.")
	}

	if len(planned) > maxPlannedAgents {
		return nil, nil, &Error{
			Code:    commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_LIMIT_EXCEEDED,
			Message: fmt.Sprintf("At most %d planned agents can be counted.", maxPlannedAgents),
		}
	}
	for _, id := range planned {
		if person, _ := grant.Teams().Kinds(id); person || id == "" || strings.TrimSpace(id) != id {
			return nil, []*commonv1.BlockedReason{{Code: "invalid_agent", Message: "A planned agent has no valid ID, or its ID belongs to a person.", Field: "planned_agent_ids"}}, nil
		}
	}

	pol := grant.Snapshot.Policy.Planned(grant.Target, grant.Claim.TeamID, grant.ProjectID, planned)
	people, err := principal.People(ctx, g.cfg.Store, pol, pol.Teams())
	if err != nil {
		log.FromContext(ctx).Error("cannot list who has access to a new repository", "err", err)
		return nil, nil, unavailable("Combine can't work out who would see the repository now. Try again.", "store error")
	}
	a := pol.Audience(people, grant.Target, grant.Claim.TeamID)

	something, files := a.Everyone()
	if scope == commonv1.AudienceScope_AUDIENCE_SCOPE_FORT {
		if !files {
			return blocked("audience_unsupported", "The rules of this server don't let everyone who is signed in read this repository.")
		}
		n := a.Fort()
		return effective(scope, a, "Everyone who is signed in to this server", n), nil, nil
	}
	if something {
		return blocked("isolation_unsupported", "The rules of this server let everyone who is signed in see this repository, so it can't be kept to the team.")
	}
	if !a.WholeTeam() {
		return blocked("audience_unsupported", "The rules of this server don't let everyone in the team read this repository.")
	}
	team := a.Team()
	others, open := a.Others()
	summary := count(team) + " of the team"
	if others != (policy.AudienceCount{}) {
		summary += ", and " + count(others) + " outside it, such as administrators"
	}
	if open {
		summary += ", and whoever matches a name pattern or a sign-in group in the rules of this server"
	}
	return effective(scope, a, summary, policy.AudienceCount{People: team.People + others.People, Agents: team.Agents + others.Agents}), nil, nil
}

func effective(scope commonv1.AudienceScope, a *policy.RepoAudience, summary string, n policy.AudienceCount) *commonv1.EffectiveAudience {
	return &commonv1.EffectiveAudience{
		Scope: scope, Digest: a.Digest(scope.String()), Summary: summary,
		HumanCount: uint32(n.People), AgentCount: uint32(n.Agents), //nolint:gosec // numbers of principals
	}
}

// count writes n as text, without what there is none of.
func count(n policy.AudienceCount) string {
	var parts []string
	for _, p := range []struct {
		n         int
		one, more string
	}{{n.People, "person", "people"}, {n.Agents, "agent", "agents"}} {
		switch p.n {
		case 0:
		case 1:
			parts = append(parts, "1 "+p.one)
		default:
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.more))
		}
	}
	return strings.Join(parts, " and ")
}

// ConfirmAudience is Authorize for the moment in which a repository becomes
// visible: it checks every right again, works out the audience anew and compares
// it with the digest that the person confirmed. Call it right before each such
// write, whatever was checked before. If the digest differs, it asks Hive for its
// teams once, because agents that the person confirmed may be missing here.
func (g *Gate) ConfirmAudience(ctx context.Context, caller auth.Identity, req Request, scope commonv1.AudienceScope, confirmed string) (*Grant, *Error) {
	grant, refused := g.Authorize(ctx, caller, req)
	if refused != nil {
		return nil, refused
	}
	same, refused := g.sameAudience(ctx, grant, scope, confirmed)
	if refused != nil || same {
		return grant, refused
	}
	if _, err := g.refresh(ctx); err != nil {
		log.FromContext(ctx).Warn("cannot refresh the teams from Hive", "err", err)
	}
	if grant, refused = g.Authorize(ctx, caller, req); refused != nil {
		return nil, refused
	}
	if same, refused = g.sameAudience(ctx, grant, scope, confirmed); refused != nil {
		return nil, refused
	}
	if !same {
		return nil, notConfirmed()
	}
	return grant, nil
}

// ConfirmAudienceIn is ConfirmAudience inside of tx, the transaction that makes the
// repository visible. It reads the rules, teams and people anew in tx, and asks
// nobody else. It records nothing: call ConfirmAudience first.
func (g *Gate) ConfirmAudienceIn(ctx context.Context, tx domain.Store, caller auth.Identity, req Request, scope commonv1.AudienceScope, confirmed string) *Error {
	if g == nil || g.cfg.Policies == nil {
		return denied("this server does not act for others")
	}
	in := &Gate{cfg: Config{Policies: g.cfg.Policies.In(tx), Store: tx, Issuer: g.cfg.Issuer}}
	snap := in.cfg.Policies.Snapshot(ctx)
	if !mayDelegate(snap, caller, req) {
		return denied("the service lost " + req.Operation.Permission)
	}
	grant, refused := in.authorizeActor(ctx, snap, caller, req)
	if refused != nil {
		return refused
	}
	same, refused := in.sameAudience(ctx, grant, scope, confirmed)
	if refused == nil && !same {
		refused = notConfirmed()
	}
	return refused
}

func notConfirmed() *Error {
	return &Error{
		Code:    commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED,
		Message: "Who would see the repository is no longer what was confirmed. Confirm it again.",
	}
}

func (g *Gate) sameAudience(ctx context.Context, grant *Grant, scope commonv1.AudienceScope, confirmed string) (bool, *Error) {
	audience, reasons, refused := g.Audience(ctx, grant, scope, nil)
	if refused != nil {
		return false, refused
	}
	if i := slices.IndexFunc(reasons, func(r *commonv1.BlockedReason) bool { return r.GetField() == audienceField }); i >= 0 {
		return false, &Error{Code: commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED, Message: reasons[i].GetMessage()}
	}
	return confirmed != "" && audience.GetDigest() == confirmed, nil
}

// RepoNameTaken reports whether a repository has this name.
func (g *Gate) RepoNameTaken(ctx context.Context, name string) (bool, *Error) {
	_, err := g.cfg.Store.GetRepoByName(ctx, name)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, domain.ErrRepoNotFound), errors.Is(err, domain.ErrNotFound):
		return false, nil
	}
	log.FromContext(ctx).Error("cannot look up a repository name", "err", err)
	return false, unavailable("Combine can't check the name now. Try again.", "store error")
}
