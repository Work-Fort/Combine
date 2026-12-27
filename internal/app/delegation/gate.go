package delegation

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/principal"
)

// Agent is what Hive says now about an agent.
type Agent struct {
	ID      string
	Enabled bool
	// ProjectID is the ID of the project that the agent works on.
	ProjectID string
}

// Agents looks up agents in Hive, by their exact ID, for every call. An unknown
// agent is domain.ErrNotFound.
type Agents interface {
	Agent(ctx context.Context, id string) (Agent, error)
}

// Config is what a Gate works with.
type Config struct {
	Policies *policy.Provider
	Store    domain.Store
	// Issuer is the issuer that the tokens of people carry, exactly. Without it
	// nobody can be acted for but agents.
	Issuer string
	// Refresh asks Hive for its teams at once. It may be nil.
	Refresh func(context.Context) error
	// Agents is nil if this server can't look agents up. Then it refuses to act for
	// any.
	Agents Agents
}

// Gate decides about calls on behalf of others. A nil *Gate refuses all.
type Gate struct{ cfg Config }

// NewGate returns a Gate.
func NewGate(cfg Config) *Gate { return &Gate{cfg: cfg} }

// Operation is something that a service may do on behalf of someone else.
type Operation struct {
	// Permission is what the service needs, one of policy.CapDelegate*.
	Permission string
	// Context is the only context that the operation takes.
	Context ContextKind
	// May decides whether the actor may do it now, by their own rights.
	May func(*Grant) bool
}

// The operations of the routes in combine/v1/repo_provisioning.proto.
var (
	// PreviewRepo needs no right to create, because the answer says whether the
	// person has it. But only members of the team, and those who may create
	// anywhere, may know about the team.
	PreviewRepo = Operation{Permission: policy.CapDelegateRepoPreview, Context: PreviewContext, May: func(g *Grant) bool {
		return g.Teams().HasMember(g.Claim.TeamID, g.Claim.Actor) || g.MayCreate()
	}}
	// DeleteRepo and DeleteWebhook undo what a run created for the same person: the
	// replay key makes sure of that. Whoever may create here may do it.
	CreateRepo    = Operation{Permission: policy.CapDelegateRepoCreate, Context: ExecutionContext, May: (*Grant).MayCreate}
	DeleteRepo    = Operation{Permission: domain.CapDelegateRepoConditionalDelete, Context: ExecutionContext, May: (*Grant).MayCreate}
	DeleteWebhook = Operation{Permission: domain.CapDelegateWebhookConditionalDelete, Context: ExecutionContext, May: (*Grant).MayCreate}

	// An import is only for the person that it was started for. The replay key and
	// the import itself make sure of that.
	StartImport  = Operation{Permission: domain.CapDelegateImportStart, Context: ExecutionContext, May: (*Grant).MayCreate}
	CancelImport = Operation{Permission: domain.CapDelegateImportCancel, Context: ExecutionContext, May: (*Grant).MayCreate}
	ResumeImport = Operation{Permission: domain.CapDelegateImportResume, Context: ExecutionContext, May: (*Grant).MayCreate}
	// ReadImport is for members of the team too, like a preview.
	ReadImport = Operation{Permission: domain.CapDelegateImportStatus, Context: ExecutionContext, May: PreviewRepo.May}
)

// CreateWebhook needs webhook:admin on the repository. The person that a run
// created the repository for doesn't have that by the usual rules, so sameRun lets
// them add the webhooks of that very run, if they may still create here.
func CreateWebhook(sameRun bool) Operation {
	return Operation{Permission: domain.CapDelegateWebhookCreate, Context: ExecutionContext, May: func(g *Grant) bool {
		if g.ProjectID == "" || g.Target == "" {
			return false
		}
		return g.Snapshot.Policy.Allows(g.Actor, "webhook:admin", g.Target, "") || sameRun && g.MayCreate()
	}}
}

// Request is one call.
type Request struct {
	Operation Operation
	Claim     Claim
	// ProjectID is the Hive project that the call names or that its target belongs
	// to. It is empty if there is none yet.
	ProjectID string
	// Target is what the call is about: for a new repository, its name.
	Target string
}

// Grant is an allowed call. It holds for this call only: a replay asks again.
type Grant struct {
	Request
	// Snapshot is what the decision was made by.
	Snapshot policy.Snapshot
	// Actor has the actor's own rights, never those of the service.
	Actor policy.Caller
}

// Teams returns the teams that the decision was made by.
func (g *Grant) Teams() *policy.Teams { return g.Snapshot.Teams }

// MayCreate reports whether the actor may create the repository Target in the
// team, for the project if there is one.
func (g *Grant) MayCreate() bool {
	return g.Snapshot.Policy.MayCreateIn(g.Actor, g.Target, g.Claim.TeamID, g.ProjectID)
}

// Authorize makes the six checks of the contract for one call of caller, a
// verified identity. Call it for every call, replays included, before anything
// else. It records the outcome with both identities.
func (g *Gate) Authorize(ctx context.Context, caller auth.Identity, req Request) (*Grant, *Error) {
	if g == nil || g.cfg.Policies == nil {
		return nil, denied("this server does not act for others")
	}
	if req.Claim.kind != req.Operation.Context {
		return nil, invalidContext("This call takes another context.")
	}
	// Rights from an earlier try don't count, nor those of a moment ago.
	g.cfg.Policies.Invalidate()
	snap := g.cfg.Policies.Snapshot(ctx)
	// Before anything about the team or the actor, so that a caller without the
	// right learns nothing. It isn't recorded either: anyone could fill the trail.
	if !mayDelegate(snap, caller, req) {
		err := denied("the service has no " + req.Operation.Permission + " for this team")
		g.log(ctx, caller, req, err)
		return nil, err
	}

	grant, refused := g.authorizeActor(ctx, snap, caller, req)
	if err := g.record(ctx, caller, req, refused); err != nil {
		log.FromContext(ctx).Error("cannot record a call on behalf of someone else, so it is refused", "err", err)
		return nil, unavailable("This can't be recorded now, so it wasn't done. Try again.", "no audit record")
	}
	if refused != nil {
		return nil, refused
	}
	return grant, nil
}

func mayDelegate(snap policy.Snapshot, caller auth.Identity, req Request) bool {
	// Without a policy everything is allowed elsewhere, but never this.
	return snap.Policy != nil && policy.ScopeAllows(caller.Scopes, req.Operation.Permission) &&
		snap.Policy.MayDelegate(policy.CallerOf(caller), req.Operation.Permission, req.Claim.TeamID)
}

// authorizeActor makes the checks after the one of the caller.
func (g *Gate) authorizeActor(ctx context.Context, snap policy.Snapshot, caller auth.Identity, req Request) (*Grant, *Error) {
	who := req.Claim.Actor
	switch {
	case who.Kind == domain.PrincipalAgent && req.Claim.Issuer != AgentIssuer:
		return nil, denied("an agent has the issuer " + AgentIssuer)
	case who.Kind == domain.PrincipalUser && (g.cfg.Issuer == "" || g.cfg.Issuer == AgentIssuer || req.Claim.Issuer != g.cfg.Issuer):
		return nil, denied("the issuer is not the one of this server's people")
	}

	known := func(t *policy.Teams) bool {
		return t.HasTeam(req.Claim.TeamID) && (req.ProjectID == "" || t.HasProject(req.ProjectID))
	}
	if !known(snap.Teams) {
		var err error
		if snap, err = g.refresh(ctx); err != nil {
			log.FromContext(ctx).Warn("cannot refresh the teams from Hive", "err", err)
		}
		if !mayDelegate(snap, caller, req) {
			return nil, denied("the service lost " + req.Operation.Permission)
		}
		if !known(snap.Teams) {
			return nil, unavailable("Combine doesn't know this team or project yet. Try again.", "team or project missing in the directory")
		}
	}
	if req.ProjectID != "" && snap.Teams.Owner(req.ProjectID).TeamID != req.Claim.TeamID {
		return nil, denied("the project belongs to another team")
	}

	actor, refused := g.actor(ctx, snap, req)
	if refused != nil {
		return nil, refused
	}
	grant := &Grant{Request: req, Snapshot: snap, Actor: actor}
	if req.Operation.May == nil || !req.Operation.May(grant) {
		return nil, denied("the actor has no right to do this")
	}
	return grant, nil
}

// actor returns the actor with their own rights, once Hive's data confirms the
// kind that the context claims.
func (g *Gate) actor(ctx context.Context, snap policy.Snapshot, req Request) (policy.Caller, *Error) {
	who := req.Claim.Actor
	isPerson, isAgent := snap.Teams.Kinds(who.ID)
	stored, err := g.cfg.Store.GetIdentityByID(ctx, who.ID)
	if err != nil && !errors.Is(err, domain.ErrIdentityNotFound) {
		log.FromContext(ctx).Error("cannot look up whom a service acts for", "err", err)
		return policy.Caller{}, unavailable("Combine can't look this person or agent up now. Try again.", "store error")
	}
	if isPerson && (isAgent || stored != nil && stored.Type == domain.IdentityTypeAgent) {
		return policy.Caller{}, denied("the ID belongs to a person and to an agent")
	}

	if who.Kind == domain.PrincipalAgent {
		if !isAgent {
			return policy.Caller{}, denied("Hive has no such agent")
		}
		if refused := g.checkAgent(ctx, snap, req); refused != nil {
			return policy.Caller{}, refused
		}
		return policy.Caller{Subject: who.ID, Username: who.ID, NameVouched: true, Principal: who}, nil
	}

	if !isPerson {
		return policy.Caller{}, denied("Hive has no such person")
	}
	// As if they were signed in, but without the groups of their token.
	id, err := principal.Preview(policy.WithProviderContext(ctx, g.cfg.Policies), g.cfg.Store, auth.Identity{Subject: who.ID, Principal: who}, who.Kind, true)
	if err != nil {
		return policy.Caller{}, denied("the person can't be resolved: " + err.Error())
	}
	return policy.CallerOf(id), nil
}

// checkAgent requires that the agent is switched on, and works on the project of
// the call.
func (g *Gate) checkAgent(ctx context.Context, snap policy.Snapshot, req Request) *Error {
	who := req.Claim.Actor
	if g.cfg.Agents == nil {
		return denied("this server can't look agents up in Hive")
	}
	a, err := g.cfg.Agents.Agent(ctx, who.ID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return denied("Hive has no such agent")
	case err != nil:
		log.FromContext(ctx).Warn("cannot look up an agent in Hive", "err", err)
		return unavailable("Combine can't look this agent up in Hive now. Try again.", "agent lookup failed")
	case a.ID != who.ID || !a.Enabled:
		return denied("the agent is switched off")
	case req.ProjectID == "" || a.ProjectID != req.ProjectID || !snap.Teams.HasMember(req.Claim.TeamID, who):
		return denied("the agent doesn't work on this project now")
	}
	return nil
}

// refresh asks Hive once and returns what is known then, also after an error.
func (g *Gate) refresh(ctx context.Context) (policy.Snapshot, error) {
	var err error
	if g.cfg.Refresh != nil {
		err = g.cfg.Refresh(ctx)
	}
	g.cfg.Policies.Invalidate()
	return g.cfg.Policies.Snapshot(ctx), err
}

func (g *Gate) log(ctx context.Context, caller auth.Identity, req Request, refused *Error) {
	fields := []any{
		"operation", req.Operation.Permission, "caller", caller.Subject, "actor_issuer", req.Claim.Issuer, "actor", req.Claim.Actor.ID,
		"actor_kind", req.Claim.Actor.Kind, "team", req.Claim.TeamID, "project", req.ProjectID, "target", req.Target,
	}
	logger := log.FromContext(ctx)
	if refused != nil {
		logger.Warn("refused a call on behalf of someone else", append(slices.Clip(fields), "reason", refused.Error())...)
		return
	}
	logger.Info("allowed a call on behalf of someone else", fields...)
}

func (g *Gate) record(ctx context.Context, caller auth.Identity, req Request, refused *Error) error {
	g.log(ctx, caller, req, refused)
	c := req.Claim
	a := &domain.DelegationAudit{
		ID: uuid.NewString(), CallerID: caller.Subject, CallerAuthMethod: caller.AuthMethod,
		ActorIssuer: c.Issuer, ActorSubject: c.Actor.ID, ActorKind: c.Actor.Kind,
		Operation: req.Operation.Permission, TeamID: c.TeamID, ProjectID: clip(req.ProjectID), Target: clip(req.Target),
		PlanID: c.PlanID, RunID: c.RunID, StepID: c.StepID,
		InstanceID: c.InstanceID, WorkItemID: c.WorkItemID, ActionID: c.ActionID, PolicyRevision: c.PolicyRevision,
		Result: domain.DelegationAllowed, CreatedAt: time.Now(),
	}
	if refused != nil {
		a.Result, a.Detail = domain.DelegationRefused, refused.Error()
	}
	return g.cfg.Store.CreateDelegationAudit(ctx, a)
}

// clip bounds a text for the audit trail that is not part of the context.
func clip(s string) string {
	if len(s) > maxField {
		s = strings.ToValidUTF8(s[:maxField], "")
	}
	return s
}

type contextKey struct{}

// WithContext returns a copy of ctx with g attached.
func WithContext(ctx context.Context, g *Gate) context.Context {
	return context.WithValue(ctx, contextKey{}, g)
}

// FromContext returns the Gate in ctx, or nil, which refuses everything.
func FromContext(ctx context.Context) *Gate {
	g, _ := ctx.Value(contextKey{}).(*Gate)
	return g
}
